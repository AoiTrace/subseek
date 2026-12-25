package tgbot

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/big"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const bindCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// Service coordinates the built-in Telegram Bot, Mini App sessions, 7/3/1 day
// dual-channel reminders, renewal request workflow, and package-scoped announcements.
type Service struct {
	db                *sql.DB
	enc               Encryptor
	users             UserProfileReader
	subscriptions     UserSubscriptionReader
	packages          PackageAccountReader
	redeem            RedeemExecutor
	smtp              SMTPSender
	client            *Client
	nowFn             func() time.Time
	bindTokenTTL      time.Duration
	miniAppSessionTTL time.Duration
	initDataMaxAge    time.Duration
	reminderInterval  time.Duration
	publicBaseURL       string
	pollErrorBackoff    time.Duration
	allowPrivateWebhook bool

	loopMu         sync.Mutex
	baseCtx        context.Context
	pollingCancel  context.CancelFunc
	reminderCancel context.CancelFunc
	pollingActive  atomic.Bool
	reminderActive atomic.Bool
	activeWorkers  atomic.Int32
	wg             sync.WaitGroup
}

// NewService constructs a tgbot Service and ensures its SQLite schema exists.
func NewService(ctx context.Context, deps Deps) (*Service, error) {
	if deps.DB == nil {
		return nil, fmt.Errorf("%w: DB is required", ErrInvalidInput)
	}
	if deps.Encryptor == nil {
		return nil, fmt.Errorf("%w: Encryptor is required", ErrInvalidInput)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := EnsureSchema(ctx, deps.DB); err != nil {
		return nil, err
	}
	nowFn := deps.Clock
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	bindTTL := deps.BindTokenTTL
	if bindTTL <= 0 {
		bindTTL = DefaultBindTokenTTL
	}
	sessTTL := deps.MiniAppSessionTTL
	if sessTTL <= 0 {
		sessTTL = DefaultMiniAppSessionTTL
	}
	initMaxAge := deps.InitDataMaxAge
	if initMaxAge <= 0 {
		initMaxAge = DefaultInitDataMaxAge
	}
	remInterval := deps.ReminderInterval
	if remInterval <= 0 {
		remInterval = DefaultReminderInterval
	}
	backoff := deps.PollErrorBackoff
	if backoff <= 0 {
		backoff = 3 * time.Second
	}

	return &Service{
		db:                deps.DB,
		enc:               deps.Encryptor,
		users:             deps.Users,
		subscriptions:     deps.Subscriptions,
		packages:          deps.Packages,
		redeem:            deps.Redeem,
		smtp:              deps.SMTP,
		client:            NewClient(deps.TelegramAPIBase),
		nowFn:             nowFn,
		bindTokenTTL:      bindTTL,
		miniAppSessionTTL: sessTTL,
		initDataMaxAge:    initMaxAge,
		reminderInterval:  remInterval,
		publicBaseURL:       strings.TrimRight(strings.TrimSpace(deps.PublicBaseURL), "/"),
		pollErrorBackoff:    backoff,
		allowPrivateWebhook: strings.TrimSpace(deps.TelegramAPIBase) != "",
	}, nil
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

// ActiveWorkerCount returns the number of currently running background goroutines.
// When bot_enabled=false and reminder_enabled=false (defaults), this is strictly 0.
func (s *Service) ActiveWorkerCount() int32 {
	return s.activeWorkers.Load()
}

// Start inspects the persisted configuration and starts only enabled background loops.
// With default settings (disabled), zero goroutines are launched.
func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.loopMu.Lock()
	s.baseCtx = ctx
	s.loopMu.Unlock()
	return s.ReconfigureLoops(ctx)
}

// Stop cancels all active loops and blocks until every background goroutine exits.
func (s *Service) Stop() {
	s.loopMu.Lock()
	pCancel := s.pollingCancel
	rCancel := s.reminderCancel
	s.pollingCancel = nil
	s.reminderCancel = nil
	s.loopMu.Unlock()

	if pCancel != nil {
		pCancel()
	}
	if rCancel != nil {
		rCancel()
	}
	s.wg.Wait()
}

// ReconfigureLoops cleanly stops any running loops, waits for zero workers, and starts
// only the loops currently enabled in tgbot_config.
func (s *Service) ReconfigureLoops(ctx context.Context) error {
	s.Stop()

	cfg, token, err := s.loadConfigWithToken(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}

	s.loopMu.Lock()
	defer s.loopMu.Unlock()

	parent := s.baseCtx
	if parent == nil {
		parent = ctx
	}
	if parent == nil || parent.Err() != nil {
		return nil
	}

	if cfg.BotEnabled && cfg.BotMode == ModePolling && token != "" {
		pCtx, pCancel := context.WithCancel(parent)
		s.pollingCancel = pCancel
		s.pollingActive.Store(true)
		s.activeWorkers.Add(1)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.activeWorkers.Add(-1)
			defer s.pollingActive.Store(false)
			s.runPollingLoop(pCtx, cfg.PollTimeoutSec)
		}()
	}

	if cfg.ReminderEnabled {
		interval := s.reminderInterval
		if cfg.ReminderIntervalSec > 0 && s.reminderInterval == DefaultReminderInterval {
			interval = time.Duration(cfg.ReminderIntervalSec) * time.Second
		}
		rCtx, rCancel := context.WithCancel(parent)
		s.reminderCancel = rCancel
		s.reminderActive.Store(true)
		s.activeWorkers.Add(1)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.activeWorkers.Add(-1)
			defer s.reminderActive.Store(false)
			s.runReminderLoop(rCtx, interval)
		}()
	}

	return nil
}

func (s *Service) runPollingLoop(ctx context.Context, timeoutSec int) {
	if timeoutSec <= 0 {
		timeoutSec = DefaultPollTimeoutSec
	}
	// Clear any stale webhook if switching to long polling.
	if _, token, err := s.loadConfigWithToken(ctx); err == nil && token != "" {
		_ = s.client.DeleteWebhook(ctx, token)
	}
	offset := s.loadUpdateOffset(ctx)

	for {
		if ctx.Err() != nil {
			return
		}
		cfg, token, err := s.loadConfigWithToken(ctx)
		if err != nil || !cfg.BotEnabled || cfg.BotMode != ModePolling || token == "" {
			return
		}
		updates, err := s.client.GetUpdates(ctx, token, offset, timeoutSec)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.pollErrorBackoff):
			}
			continue
		}
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
				s.saveUpdateOffset(ctx, offset)
			}
			_ = s.ProcessUpdate(ctx, upd)
		}
	}
}

func (s *Service) runReminderLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultReminderInterval
	}
	// Run an initial check immediately upon enabling, then tick on interval.
	_, _ = s.RunExpiryReminderScan(ctx, s.now())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = s.RunExpiryReminderScan(ctx, s.now())
		}
	}
}

func (s *Service) loadUpdateOffset(ctx context.Context) int64 {
	var offset int64
	_ = s.db.QueryRowContext(ctx, `SELECT last_update_id FROM tgbot_update_offsets WHERE id = 1`).Scan(&offset)
	return offset
}

func (s *Service) saveUpdateOffset(ctx context.Context, offset int64) {
	_, _ = s.db.ExecContext(ctx, `UPDATE tgbot_update_offsets SET last_update_id = ?, updated_at = ? WHERE id = 1`, offset, formatDBTime(s.now()))
}

// GetStatus returns runtime state including live worker goroutine count.
func (s *Service) GetStatus(ctx context.Context) (BotStatus, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return BotStatus{}, err
	}
	return BotStatus{
		BotEnabled:        cfg.BotEnabled,
		BotMode:           cfg.BotMode,
		ReminderEnabled:   cfg.ReminderEnabled,
		ActiveWorkers:     s.ActiveWorkerCount(),
		PollingActive:     s.pollingActive.Load(),
		ReminderActive:    s.reminderActive.Load(),
		BotUsername:       cfg.BotUsername,
		TokenConfigured:   cfg.TokenConfigured,
		WebhookConfigured: cfg.WebhookConfigured,
	}, nil
}

type rawConfig struct {
	BotConfig
	botTokenEnc       string
	webhookSecretHash string
}

func (s *Service) loadRawConfig(ctx context.Context) (rawConfig, error) {
	var (
		rc              rawConfig
		botEnabled      int
		reminderEnabled int
		daysJSON        string
		updatedRaw      string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT bot_enabled, bot_mode, bot_token_enc, webhook_secret_hash, webhook_secret_prefix,
		       webhook_url, mini_app_url, bot_username, broadcast_chat_id,
		       reminder_enabled, reminder_days_json, reminder_interval_sec, poll_timeout_sec, updated_at
		FROM tgbot_config WHERE id = 1
	`).Scan(
		&botEnabled, &rc.BotMode, &rc.botTokenEnc, &rc.webhookSecretHash, &rc.WebhookSecretPrefix,
		&rc.WebhookURL, &rc.MiniAppURL, &rc.BotUsername, &rc.BroadcastChatID,
		&reminderEnabled, &daysJSON, &rc.ReminderIntervalSec, &rc.PollTimeoutSec, &updatedRaw,
	)
	if err != nil {
		return rawConfig{}, err
	}
	rc.BotEnabled = botEnabled != 0
	rc.ReminderEnabled = reminderEnabled != 0
	rc.ReminderDays = parseReminderDays(daysJSON)
	rc.TokenConfigured = rc.botTokenEnc != ""
	rc.WebhookConfigured = rc.webhookSecretHash != ""
	rc.UpdatedAt = parseDBTime(updatedRaw)
	if rc.botTokenEnc != "" {
		if plain, decErr := s.enc.Decrypt(rc.botTokenEnc); decErr == nil {
			rc.BotTokenMasked = maskSecret(plain)
		} else {
			rc.BotTokenMasked = "****"
		}
	}
	return rc, nil
}

func (s *Service) loadConfigWithToken(ctx context.Context) (BotConfig, string, error) {
	rc, err := s.loadRawConfig(ctx)
	if err != nil {
		return BotConfig{}, "", err
	}
	var token string
	if rc.botTokenEnc != "" {
		plain, decErr := s.enc.Decrypt(rc.botTokenEnc)
		if decErr != nil {
			return rc.BotConfig, "", fmt.Errorf("decrypt bot token: %w", decErr)
		}
		token = strings.TrimSpace(plain)
	}
	return rc.BotConfig, token, nil
}

func (s *Service) loadWebhookSecretHash(ctx context.Context) (string, error) {
	rc, err := s.loadRawConfig(ctx)
	if err != nil {
		return "", err
	}
	return rc.webhookSecretHash, nil
}

// GetConfig returns the admin-visible config with secrets masked.
func (s *Service) GetConfig(ctx context.Context) (BotConfig, error) {
	rc, err := s.loadRawConfig(ctx)
	if err != nil {
		return BotConfig{}, err
	}
	return rc.BotConfig, nil
}

// UpdateConfig persists bot settings, encrypts Bot Token with AES-256-GCM, stores
// Webhook Secret as SHA-256 hash, and hot-reconfigures background loops.
func (s *Service) UpdateConfig(ctx context.Context, req UpdateBotConfigRequest) (BotConfig, error) {
	cur, err := s.loadRawConfig(ctx)
	if err != nil {
		return BotConfig{}, err
	}

	botEnabled := cur.BotEnabled
	if req.BotEnabled != nil {
		botEnabled = *req.BotEnabled
	}
	botMode := cur.BotMode
	if req.BotMode != nil {
		m := strings.ToLower(strings.TrimSpace(*req.BotMode))
		if m != ModeWebhook && m != ModePolling {
			return BotConfig{}, fmt.Errorf("%w: bot_mode must be webhook or polling", ErrInvalidInput)
		}
		botMode = m
	}

	tokenEnc := cur.botTokenEnc
	if req.ClearBotToken {
		tokenEnc = ""
	} else if req.BotToken != nil && strings.TrimSpace(*req.BotToken) != "" {
		encToken, eErr := s.enc.Encrypt(strings.TrimSpace(*req.BotToken))
		if eErr != nil {
			return BotConfig{}, fmt.Errorf("encrypt bot token: %w", eErr)
		}
		tokenEnc = encToken
	}

	secretHash := cur.webhookSecretHash
	secretPrefix := cur.WebhookSecretPrefix
	if req.WebhookSecret != nil && strings.TrimSpace(*req.WebhookSecret) != "" {
		rawSecret := strings.TrimSpace(*req.WebhookSecret)
		secretHash = sha256Hex(rawSecret)
		secretPrefix = tokenPrefix(rawSecret)
	}

	webhookURL := cur.WebhookURL
	if req.WebhookURL != nil {
		candidate := strings.TrimSpace(*req.WebhookURL)
		if candidate != "" && !s.allowPrivateWebhook {
			if err := validateWebhookURL(ctx, candidate); err != nil {
				return BotConfig{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
			}
		}
		webhookURL = candidate
	}
	miniAppURL := cur.MiniAppURL
	if req.MiniAppURL != nil {
		miniAppURL = strings.TrimSpace(*req.MiniAppURL)
	}
	botUsername := cur.BotUsername
	if req.BotUsername != nil {
		botUsername = strings.TrimPrefix(strings.TrimSpace(*req.BotUsername), "@")
	}
	broadcastChatID := cur.BroadcastChatID
	if req.BroadcastChatID != nil {
		broadcastChatID = strings.TrimSpace(*req.BroadcastChatID)
	}
	reminderEnabled := cur.ReminderEnabled
	if req.ReminderEnabled != nil {
		reminderEnabled = *req.ReminderEnabled
	}
	days := cur.ReminderDays
	if len(req.ReminderDays) > 0 {
		days = normalizeReminderDays(req.ReminderDays)
	}
	daysJSON, _ := json.Marshal(days)

	remInterval := cur.ReminderIntervalSec
	if req.ReminderIntervalSec != nil && *req.ReminderIntervalSec >= 10 {
		remInterval = *req.ReminderIntervalSec
	}
	pollTimeout := cur.PollTimeoutSec
	if req.PollTimeoutSec != nil && *req.PollTimeoutSec >= 1 && *req.PollTimeoutSec <= 60 {
		pollTimeout = *req.PollTimeoutSec
	}

	_, err = s.db.ExecContext(ctx, `
		UPDATE tgbot_config SET
			bot_enabled = ?, bot_mode = ?, bot_token_enc = ?,
			webhook_secret_hash = ?, webhook_secret_prefix = ?,
			webhook_url = ?, mini_app_url = ?, bot_username = ?, broadcast_chat_id = ?,
			reminder_enabled = ?, reminder_days_json = ?, reminder_interval_sec = ?,
			poll_timeout_sec = ?, updated_at = ?
		WHERE id = 1
	`,
		boolInt(botEnabled), botMode, tokenEnc,
		secretHash, secretPrefix,
		webhookURL, miniAppURL, botUsername, broadcastChatID,
		boolInt(reminderEnabled), string(daysJSON), remInterval,
		pollTimeout, formatDBTime(s.now()),
	)
	if err != nil {
		return BotConfig{}, err
	}

	// Best-effort webhook registration when explicitly configured and switched on.
	if botEnabled && botMode == ModeWebhook && webhookURL != "" && tokenEnc != "" && req.WebhookSecret != nil && strings.TrimSpace(*req.WebhookSecret) != "" {
		if plain, decErr := s.enc.Decrypt(tokenEnc); decErr == nil {
			_ = s.client.SetWebhook(ctx, plain, webhookURL, strings.TrimSpace(*req.WebhookSecret))
		}
	}

	if err := s.ReconfigureLoops(ctx); err != nil {
		return BotConfig{}, err
	}
	return s.GetConfig(ctx)
}

// TestBot verifies the configured bot token via getMe and optionally sends a ping to broadcast_chat_id.
func (s *Service) TestBot(ctx context.Context, sendTestMessage bool) (BotUser, error) {
	cfg, token, err := s.loadConfigWithToken(ctx)
	if err != nil {
		return BotUser{}, err
	}
	if token == "" {
		return BotUser{}, ErrBotDisabled
	}
	me, err := s.client.GetMe(ctx, token)
	if err != nil {
		return BotUser{}, err
	}
	if me.Username != "" && me.Username != cfg.BotUsername {
		_, _ = s.db.ExecContext(ctx, `UPDATE tgbot_config SET bot_username = ?, updated_at = ? WHERE id = 1`, me.Username, formatDBTime(s.now()))
	}
	if sendTestMessage && cfg.BroadcastChatID != "" {
		err = s.client.SendMessage(ctx, token, SendMessageRequest{
			ChatID: cfg.BroadcastChatID,
			Text:   fmt.Sprintf("✅ <b>Subseek Bot 连通性测试成功</b>\nBot: @%s", html.EscapeString(me.Username)),
		})
	}
	return me, err
}

// CreateBindToken generates a one-time short-lived binding token (10 minutes default).
// Only the SHA-256 hash and display prefix are persisted in SQLite.
func (s *Service) CreateBindToken(ctx context.Context, username string) (BindTokenResult, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return BindTokenResult{}, fmt.Errorf("%w: username is required", ErrInvalidInput)
	}
	raw, err := generateBindCode(12)
	if err != nil {
		return BindTokenResult{}, err
	}
	now := s.now()
	expiresAt := now.Add(s.bindTokenTTL)
	hash := sha256Hex(raw)
	prefix := tokenPrefix(raw)

	_, _ = s.db.ExecContext(ctx, `DELETE FROM tgbot_bind_tokens WHERE expires_at <= ? OR used_at IS NOT NULL`, formatDBTime(now))
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO tgbot_bind_tokens (token_hash, token_prefix, username, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, hash, prefix, username, formatDBTime(expiresAt), formatDBTime(now))
	if err != nil {
		return BindTokenResult{}, fmt.Errorf("store bind token: %w", err)
	}
	return BindTokenResult{
		Token:       raw,
		TokenPrefix: prefix,
		Command:     "/bind " + raw,
		ExpiresAt:   expiresAt,
	}, nil
}

func generateBindCode(length int) (string, error) {
	maxIdx := big.NewInt(int64(len(bindCodeAlphabet)))
	out := make([]byte, length)
	for i := range out {
		n, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			return "", err
		}
		out[i] = bindCodeAlphabet[n.Int64()]
	}
	return "BND-" + string(out), nil
}

// ConsumeBindToken atomically consumes a one-time bind token and binds tgUserID to that username.
func (s *Service) ConsumeBindToken(ctx context.Context, rawToken string, tgUserID int64, tgUsername, tgFirstName string) (Binding, error) {
	normalized := strings.ToUpper(strings.TrimSpace(rawToken))
	if normalized == "" || tgUserID == 0 {
		return Binding{}, ErrInvalidBindToken
	}
	now := s.now()
	nowStr := formatDBTime(now)
	hash := sha256Hex(normalized)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()

	var (
		tokID      int64
		username   string
		expiresRaw string
		usedRaw    sql.NullString
	)
	err = tx.QueryRowContext(ctx, `
		SELECT id, username, expires_at, used_at
		FROM tgbot_bind_tokens
		WHERE token_hash = ?
	`, hash).Scan(&tokID, &username, &expiresRaw, &usedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, ErrInvalidBindToken
	}
	if err != nil {
		return Binding{}, err
	}
	if usedRaw.Valid && strings.TrimSpace(usedRaw.String) != "" {
		return Binding{}, ErrInvalidBindToken
	}
	expiresAt := parseDBTime(expiresRaw)
	if expiresAt.IsZero() || !expiresAt.After(now) {
		return Binding{}, ErrInvalidBindToken
	}

	res, err := tx.ExecContext(ctx, `UPDATE tgbot_bind_tokens SET used_at = ? WHERE id = ? AND used_at IS NULL`, nowStr, tokID)
	if err != nil {
		return Binding{}, err
	}
	if affected, _ := res.RowsAffected(); affected != 1 {
		return Binding{}, ErrInvalidBindToken
	}

	// Replace any existing binding for either this tg_user_id or username cleanly.
	_, _ = tx.ExecContext(ctx, `DELETE FROM tgbot_bindings WHERE tg_user_id = ? OR username = ?`, tgUserID, username)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO tgbot_bindings (tg_user_id, username, tg_username, tg_first_name, bound_at)
		VALUES (?, ?, ?, ?, ?)
	`, tgUserID, username, strings.TrimSpace(tgUsername), strings.TrimSpace(tgFirstName), nowStr)
	if err != nil {
		return Binding{}, err
	}
	if err := tx.Commit(); err != nil {
		return Binding{}, err
	}
	return Binding{
		TGUserID:    tgUserID,
		Username:    username,
		TGUsername:  strings.TrimSpace(tgUsername),
		TGFirstName: strings.TrimSpace(tgFirstName),
		BoundAt:     now,
	}, nil
}

// GetBindingByTGUserID looks up a binding by Telegram user ID.
func (s *Service) GetBindingByTGUserID(ctx context.Context, tgUserID int64) (Binding, error) {
	var (
		b        Binding
		boundRaw string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT tg_user_id, username, tg_username, tg_first_name, bound_at
		FROM tgbot_bindings WHERE tg_user_id = ?
	`, tgUserID).Scan(&b.TGUserID, &b.Username, &b.TGUsername, &b.TGFirstName, &boundRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, ErrNotBound
	}
	if err != nil {
		return Binding{}, err
	}
	b.BoundAt = parseDBTime(boundRaw)
	return b, nil
}

// GetBindingByUsername looks up a binding by panel username.
func (s *Service) GetBindingByUsername(ctx context.Context, username string) (Binding, error) {
	var (
		b        Binding
		boundRaw string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT tg_user_id, username, tg_username, tg_first_name, bound_at
		FROM tgbot_bindings WHERE username = ?
	`, strings.TrimSpace(username)).Scan(&b.TGUserID, &b.Username, &b.TGUsername, &b.TGFirstName, &boundRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, ErrNotBound
	}
	if err != nil {
		return Binding{}, err
	}
	b.BoundAt = parseDBTime(boundRaw)
	return b, nil
}

// ListBindings lists all Telegram user bindings.
func (s *Service) ListBindings(ctx context.Context) ([]Binding, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tg_user_id, username, tg_username, tg_first_name, bound_at
		FROM tgbot_bindings ORDER BY bound_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Binding, 0)
	for rows.Next() {
		var (
			b        Binding
			boundRaw string
		)
		if err := rows.Scan(&b.TGUserID, &b.Username, &b.TGUsername, &b.TGFirstName, &boundRaw); err != nil {
			return nil, err
		}
		b.BoundAt = parseDBTime(boundRaw)
		out = append(out, b)
	}
	return out, rows.Err()
}

// UnbindByTGUserID removes a binding by Telegram user ID.
func (s *Service) UnbindByTGUserID(ctx context.Context, tgUserID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM tgbot_bindings WHERE tg_user_id = ?`, tgUserID)
	return err
}

// UnbindByUsername removes a binding by panel username.
func (s *Service) UnbindByUsername(ctx context.Context, username string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM tgbot_bindings WHERE username = ?`, strings.TrimSpace(username))
	return err
}

// ProcessUpdate dispatches one Telegram Update (message command or callback query).
func (s *Service) ProcessUpdate(ctx context.Context, upd Update) error {
	if upd.CallbackQuery != nil {
		return s.handleCallbackQuery(ctx, upd.CallbackQuery)
	}
	if upd.Message != nil && upd.Message.From != nil {
		return s.handleMessage(ctx, upd.Message)
	}
	return nil
}

func (s *Service) handleMessage(ctx context.Context, msg *Message) error {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return nil
	}
	chatID := msg.Chat.ID
	if chatID == 0 && msg.From != nil {
		chatID = msg.From.ID
	}
	fields := strings.Fields(text)
	cmd := strings.ToLower(fields[0])
	if at := strings.IndexByte(cmd, '@'); at >= 0 {
		cmd = cmd[:at]
	}
	arg := ""
	if len(fields) > 1 {
		arg = strings.TrimSpace(strings.Join(fields[1:], " "))
	}

	switch cmd {
	case "/start":
		return s.cmdStart(ctx, chatID, msg.From, arg)
	case "/bind":
		return s.cmdBind(ctx, chatID, msg.From, arg)
	case "/unbind":
		return s.cmdUnbind(ctx, chatID, msg.From.ID)
	case "/traffic":
		return s.cmdTraffic(ctx, chatID, msg.From.ID)
	case "/sub":
		return s.cmdSub(ctx, chatID, msg.From.ID)
	case "/renew":
		return s.cmdRenew(ctx, chatID, msg.From.ID)
	default:
		return s.reply(ctx, chatID, "可用命令：\n/start - 主菜单与 Mini App\n/bind &lt;绑定码&gt; - 绑定面板账号\n/traffic - 查看套餐流量与到期时间\n/sub - 获取客户端订阅链接\n/renew - 一键申请续费\n/unbind - 解除账号绑定", s.mainMenuMarkup(ctx))
	}
}

func (s *Service) cmdStart(ctx context.Context, chatID int64, from *BotUser, arg string) error {
	if arg != "" {
		// 1) If arg is a valid one-time bind token (e.g. deep-link /start BND-XXXX), bind immediately.
		if b, err := s.ConsumeBindToken(ctx, arg, from.ID, from.Username, from.FirstName); err == nil {
			return s.reply(ctx, chatID, fmt.Sprintf("✅ <b>绑定成功</b>\n已关联面板账号：<code>%s</code>\n\n发送 /traffic 查看流量，/sub 获取订阅链接。", html.EscapeString(b.Username)), s.mainMenuMarkup(ctx))
		}
		// 2) Otherwise treat arg as a redeem code and redeem via RedeemExecutor.
		binding, err := s.GetBindingByTGUserID(ctx, from.ID)
		if err != nil {
			return s.reply(ctx, chatID, "⚠️ 当前 Telegram 账号尚未绑定面板账户。\n请先在面板「公告与 TG Bot」页面生成一次性绑定码，然后发送 <code>/bind 绑定码</code> 后再核销兑换码。", s.mainMenuMarkup(ctx))
		}
		if s.redeem == nil {
			return s.reply(ctx, chatID, "⚠️ 当前实例未启用兑换码核销服务。", s.mainMenuMarkup(ctx))
		}
		outcome, rErr := s.redeem.Redeem(ctx, arg, binding.Username, 0)
		if rErr != nil {
			return s.reply(ctx, chatID, fmt.Sprintf("❌ 兑换码核销失败：%s", html.EscapeString(rErr.Error())), s.mainMenuMarkup(ctx))
		}
		msg := fmt.Sprintf("🎉 <b>兑换码核销成功</b>\n账号：<code>%s</code>\n类型：%s", html.EscapeString(binding.Username), html.EscapeString(outcome.Purpose))
		if outcome.PackageName != "" {
			msg += fmt.Sprintf("\n套餐：%s", html.EscapeString(outcome.PackageName))
		}
		if outcome.DurationDays > 0 {
			msg += fmt.Sprintf("\n时长：+%d 天", outcome.DurationDays)
		}
		if outcome.TrafficBytes > 0 {
			msg += fmt.Sprintf("\n流量：%s", formatBytesHuman(outcome.TrafficBytes))
		}
		if outcome.Message != "" {
			msg += "\n" + html.EscapeString(outcome.Message)
		}
		return s.reply(ctx, chatID, msg, s.mainMenuMarkup(ctx))
	}

	greeting := "欢迎使用 <b>Subseek Bot</b>！"
	if b, err := s.GetBindingByTGUserID(ctx, from.ID); err == nil {
		greeting += fmt.Sprintf("\n当前已绑定账号：<code>%s</code>", html.EscapeString(b.Username))
	} else {
		greeting += "\n尚未绑定账号，请在面板生成一次性绑定码后发送 <code>/bind 绑定码</code>。"
	}
	greeting += "\n\n点击下方按钮打开 Mini App 或快速查询："
	return s.reply(ctx, chatID, greeting, s.mainMenuMarkup(ctx))
}

func (s *Service) cmdBind(ctx context.Context, chatID int64, from *BotUser, code string) error {
	if code == "" {
		return s.reply(ctx, chatID, "请提供绑定码：<code>/bind BND-XXXXXXXXXXXX</code>", nil)
	}
	b, err := s.ConsumeBindToken(ctx, code, from.ID, from.Username, from.FirstName)
	if err != nil {
		return s.reply(ctx, chatID, "❌ 绑定码无效、已使用或已过期（有效期 10 分钟）。", nil)
	}
	return s.reply(ctx, chatID, fmt.Sprintf("✅ <b>绑定成功！</b>\n面板账号：<code>%s</code>\nTG ID：<code>%d</code>", html.EscapeString(b.Username), b.TGUserID), s.mainMenuMarkup(ctx))
}

func (s *Service) cmdUnbind(ctx context.Context, chatID, tgUserID int64) error {
	if err := s.UnbindByTGUserID(ctx, tgUserID); err != nil {
		return s.reply(ctx, chatID, "❌ 解绑失败："+html.EscapeString(err.Error()), nil)
	}
	return s.reply(ctx, chatID, "✅ 已解除与面板账号的绑定。", nil)
}

func (s *Service) cmdTraffic(ctx context.Context, chatID, tgUserID int64) error {
	b, err := s.GetBindingByTGUserID(ctx, tgUserID)
	if err != nil {
		return s.reply(ctx, chatID, "⚠️ 请先发送 <code>/bind 绑定码</code> 绑定面板账号。", nil)
	}
	pkgs, err := s.listUserPackages(ctx, b.Username)
	if err != nil {
		return s.reply(ctx, chatID, "❌ 读取套餐失败："+html.EscapeString(err.Error()), nil)
	}
	if len(pkgs) == 0 {
		return s.reply(ctx, chatID, fmt.Sprintf("账号 <code>%s</code> 当前暂无绑定套餐。", html.EscapeString(b.Username)), s.mainMenuMarkup(ctx))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "📊 <b>%s 的套餐流量</b>\n", html.EscapeString(b.Username))
	var rows [][]InlineKeyboardButton
	for _, p := range pkgs {
		name := p.PackageName
		if name == "" {
			name = fmt.Sprintf("套餐 #%d", p.PackageID)
		}
		if p.Label != "" {
			name = fmt.Sprintf("%s (%s)", name, p.Label)
		}
		limitStr := "不限"
		if p.TrafficLimitBytes > 0 {
			limitStr = formatBytesHuman(p.TrafficLimitBytes)
		}
		expStr := "永久有效"
		if p.ExpiresAt != nil {
			rem := p.ExpiresAt.Sub(s.now())
			if rem <= 0 {
				expStr = "已到期"
			} else {
				expStr = fmt.Sprintf("%s（剩余 %.1f 天）", p.ExpiresAt.Format("2006-01-02"), rem.Hours()/24)
			}
		}
		mult := p.Multiplier
		if mult <= 0 {
			mult = 1.0
		}
		fmt.Fprintf(&sb, "\n• <b>%s</b> [%s]\n  已用/总量：%s / %s（计费：%s，倍率 x%.2f）\n  到期：%s\n",
			html.EscapeString(name),
			html.EscapeString(p.Status),
			formatBytesHuman(p.TrafficUsedUp+p.TrafficUsedDown),
			limitStr,
			formatBytesHuman(p.TrafficBilled),
			mult,
			expStr,
		)
		rows = append(rows, []InlineKeyboardButton{
			{Text: fmt.Sprintf("🔄 申请续费：%s", name), CallbackData: fmt.Sprintf("renew:%d", p.ID)},
		})
	}
	if mini := s.effectiveMiniAppURL(ctx); mini != "" {
		rows = append(rows, []InlineKeyboardButton{{Text: "📱 打开 Mini App", WebApp: &WebAppInfo{URL: mini}}})
	}
	return s.reply(ctx, chatID, sb.String(), &InlineKeyboardMarkup{InlineKeyboard: rows})
}

func (s *Service) cmdSub(ctx context.Context, chatID, tgUserID int64) error {
	b, err := s.GetBindingByTGUserID(ctx, tgUserID)
	if err != nil {
		return s.reply(ctx, chatID, "⚠️ 请先发送 <code>/bind 绑定码</code> 绑定面板账号。", nil)
	}
	links, err := s.listUserSubscriptionLinks(ctx, b.Username)
	if err != nil {
		return s.reply(ctx, chatID, "❌ 获取订阅链接失败："+html.EscapeString(err.Error()), nil)
	}
	if len(links) == 0 {
		return s.reply(ctx, chatID, fmt.Sprintf("账号 <code>%s</code> 当前暂无可用订阅链接，请打开 Mini App 查看。", html.EscapeString(b.Username)), s.mainMenuMarkup(ctx))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "🔗 <b>%s 的客户端订阅链接</b>\n", html.EscapeString(b.Username))
	for _, l := range links {
		label := l.Name
		if l.Client != "" {
			label = fmt.Sprintf("%s (%s)", l.Name, l.Client)
		}
		fmt.Fprintf(&sb, "\n• <b>%s</b>\n<code>%s</code>\n", html.EscapeString(label), html.EscapeString(l.URL))
	}
	return s.reply(ctx, chatID, sb.String(), s.mainMenuMarkup(ctx))
}

func (s *Service) cmdRenew(ctx context.Context, chatID, tgUserID int64) error {
	b, err := s.GetBindingByTGUserID(ctx, tgUserID)
	if err != nil {
		return s.reply(ctx, chatID, "⚠️ 请先发送 <code>/bind 绑定码</code> 绑定面板账号。", nil)
	}
	var targetPkgID int64
	var pkgName string
	if pkgs, pErr := s.listUserPackages(ctx, b.Username); pErr == nil && len(pkgs) > 0 {
		targetPkgID = pkgs[0].ID
		pkgName = pkgs[0].PackageName
	}
	req, err := s.CreateRenewalRequest(ctx, b.Username, targetPkgID, pkgName, 30, "via /renew command", "bot")
	if err != nil {
		return s.reply(ctx, chatID, "❌ 创建续费申请失败："+html.EscapeString(err.Error()), nil)
	}
	return s.reply(ctx, chatID, fmt.Sprintf("✅ <b>续费申请已提交</b>\n工单号：<code>#%d</code>\n套餐：%s\n状态：待管理员审批", req.ID, html.EscapeString(req.PackageName)), s.mainMenuMarkup(ctx))
}

func (s *Service) handleCallbackQuery(ctx context.Context, cb *CallbackQuery) error {
	if cb.From == nil {
		return nil
	}
	chatID := cb.From.ID
	if cb.Message != nil && cb.Message.Chat.ID != 0 {
		chatID = cb.Message.Chat.ID
	}
	data := strings.TrimSpace(cb.Data)
	_, token, _ := s.loadConfigWithToken(ctx)

	answer := func(msg string) {
		if token != "" && cb.ID != "" {
			_ = s.client.AnswerCallbackQuery(ctx, token, cb.ID, msg)
		}
	}

	switch {
	case data == "menu:traffic":
		answer("正在查询流量...")
		return s.cmdTraffic(ctx, chatID, cb.From.ID)
	case data == "menu:sub":
		answer("正在获取订阅...")
		return s.cmdSub(ctx, chatID, cb.From.ID)
	case data == "menu:renew":
		answer("正在提交续费申请...")
		return s.cmdRenew(ctx, chatID, cb.From.ID)
	case strings.HasPrefix(data, "renew:"):
		idStr := strings.TrimPrefix(data, "renew:")
		upID, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			answer("无效套餐 ID")
			return nil
		}
		b, err := s.GetBindingByTGUserID(ctx, cb.From.ID)
		if err != nil {
			answer("请先绑定账号")
			return nil
		}
		pkgName := ""
		if pkgs, pErr := s.listUserPackages(ctx, b.Username); pErr == nil {
			for _, p := range pkgs {
				if p.ID == upID {
					pkgName = p.PackageName
					break
				}
			}
		}
		req, err := s.CreateRenewalRequest(ctx, b.Username, upID, pkgName, 30, "via Telegram inline button", "bot")
		if err != nil {
			answer("提交失败")
			return s.reply(ctx, chatID, "❌ 续费申请失败："+html.EscapeString(err.Error()), nil)
		}
		answer("续费申请已提交")
		return s.reply(ctx, chatID, fmt.Sprintf("✅ 续费申请 <code>#%d</code> 已提交，请等待管理员审批。", req.ID), s.mainMenuMarkup(ctx))
	case strings.HasPrefix(data, "admin:approve:") || strings.HasPrefix(data, "admin:reject:"):
		b, err := s.GetBindingByTGUserID(ctx, cb.From.ID)
		if err != nil {
			answer("无权限")
			return nil
		}
		profile, err := s.getUserProfile(ctx, b.Username)
		if err != nil || profile.Role != "admin" {
			answer("仅管理员可操作")
			return nil
		}
		if strings.HasPrefix(data, "admin:approve:") {
			id, err := strconv.ParseInt(strings.TrimPrefix(data, "admin:approve:"), 10, 64)
			if err != nil {
				answer("无效工单号")
				return nil
			}
			_, err = s.ApproveRenewalRequest(ctx, id, b.Username, 0, "", "Approved via Telegram")
			if err != nil {
				answer("审批失败")
				return s.reply(ctx, chatID, "❌ 审批失败："+html.EscapeString(err.Error()), nil)
			}
			answer("已批准")
			return s.reply(ctx, chatID, fmt.Sprintf("✅ 已批准续费工单 <code>#%d</code>", id), nil)
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(data, "admin:reject:"), 10, 64)
		if err != nil {
			answer("无效工单号")
			return nil
		}
		_, err = s.RejectRenewalRequest(ctx, id, b.Username, "Rejected via Telegram")
		if err != nil {
			answer("驳回失败")
			return s.reply(ctx, chatID, "❌ 驳回失败："+html.EscapeString(err.Error()), nil)
		}
		answer("已驳回")
		return s.reply(ctx, chatID, fmt.Sprintf("🚫 已驳回续费工单 <code>#%d</code>", id), nil)
	default:
		answer("")
		return nil
	}
}

func (s *Service) effectiveMiniAppURL(ctx context.Context) string {
	cfg, err := s.GetConfig(ctx)
	if err == nil && strings.TrimSpace(cfg.MiniAppURL) != "" {
		return strings.TrimSpace(cfg.MiniAppURL)
	}
	if s.publicBaseURL != "" {
		return s.publicBaseURL + "/tg-app"
	}
	return ""
}

func (s *Service) mainMenuMarkup(ctx context.Context) *InlineKeyboardMarkup {
	rows := [][]InlineKeyboardButton{
		{
			{Text: "📊 流量详情", CallbackData: "menu:traffic"},
			{Text: "🔗 订阅链接", CallbackData: "menu:sub"},
		},
		{
			{Text: "🔄 一键申请续费", CallbackData: "menu:renew"},
		},
	}
	if mini := s.effectiveMiniAppURL(ctx); mini != "" {
		rows = append(rows, []InlineKeyboardButton{
			{Text: "📱 打开 Mini App 自助门户", WebApp: &WebAppInfo{URL: mini}},
		})
	}
	return &InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (s *Service) reply(ctx context.Context, chatID int64, htmlText string, markup *InlineKeyboardMarkup) error {
	cfg, token, err := s.loadConfigWithToken(ctx)
	if err != nil {
		return err
	}
	if !cfg.BotEnabled || token == "" {
		return ErrBotDisabled
	}
	return s.client.SendMessage(ctx, token, SendMessageRequest{
		ChatID:      chatID,
		Text:        htmlText,
		ParseMode:   "HTML",
		ReplyMarkup: markup,
		DisableLink: true,
	})
}

func (s *Service) getUserProfile(ctx context.Context, username string) (UserProfile, error) {
	if s.users != nil {
		return s.users.GetUserProfile(ctx, username)
	}
	var (
		p        UserProfile
		email    sql.NullString
		nickname sql.NullString
		active   int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT username, email, nickname, role, is_active FROM users WHERE username = ?
	`, strings.TrimSpace(username)).Scan(&p.Username, &email, &nickname, &p.Role, &active)
	if err != nil {
		return UserProfile{}, err
	}
	p.Email = email.String
	p.Nickname = nickname.String
	p.IsActive = active != 0
	return p, nil
}

func (s *Service) listUserPackages(ctx context.Context, username string) ([]UserPackageView, error) {
	if s.packages != nil {
		return s.packages.ListUserPackages(ctx, username)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT up.id, up.username, up.package_id, p.name, up.label, up.status,
		       CASE WHEN up.traffic_limit_bytes > 0 THEN up.traffic_limit_bytes ELSE p.traffic_limit_bytes END,
		       up.traffic_used_up, up.traffic_used_down, up.traffic_billed,
		       CASE WHEN p.billing_direction = 'both' THEN 2.0 ELSE 1.0 END,
		       CASE WHEN up.speed_override_mbps >= 0 THEN up.speed_override_mbps ELSE p.speed_limit_mbps END,
		       up.sub_short_code, up.started_at, up.expires_at
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.username = ?
		ORDER BY up.id ASC
	`, strings.TrimSpace(username))
	if err != nil {
		// Gracefully return empty if package tables haven't been initialized in standalone tests.
		if strings.Contains(err.Error(), "no such table") {
			return []UserPackageView{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]UserPackageView, 0)
	for rows.Next() {
		var (
			v          UserPackageView
			startedRaw string
			expiresRaw sql.NullString
		)
		if err := rows.Scan(
			&v.ID, &v.Username, &v.PackageID, &v.PackageName, &v.Label, &v.Status,
			&v.TrafficLimitBytes, &v.TrafficUsedUp, &v.TrafficUsedDown, &v.TrafficBilled,
			&v.Multiplier, &v.SpeedLimitMbps, &v.SubShortCode, &startedRaw, &expiresRaw,
		); err != nil {
			return nil, err
		}
		v.StartedAt = parseDBTime(startedRaw)
		v.ExpiresAt = parseDBTimePtr(expiresRaw)
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Service) listUserSubscriptionLinks(ctx context.Context, username string) ([]UserSubscriptionLink, error) {
	if s.subscriptions != nil {
		return s.subscriptions.ListUserSubscriptionLinks(ctx, username)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT sf.name, sf.type, sf.url, COALESCE(sf.description, '')
		FROM user_subscriptions us
		JOIN subscribe_files sf ON sf.id = us.subscription_id
		WHERE us.username = ?
		ORDER BY sf.id ASC
	`, strings.TrimSpace(username))
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return []UserSubscriptionLink{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]UserSubscriptionLink, 0)
	for rows.Next() {
		var (
			name, typ, subURL, desc string
		)
		if err := rows.Scan(&name, &typ, &subURL, &desc); err != nil {
			return nil, err
		}
		out = append(out, UserSubscriptionLink{
			Name:        name,
			Type:        typ,
			Client:      detectClientLabel(name, typ),
			URL:         subURL,
			Description: desc,
		})
	}
	return out, rows.Err()
}

func detectClientLabel(name, typ string) string {
	lower := strings.ToLower(name + " " + typ)
	switch {
	case strings.Contains(lower, "surge"):
		return "Surge"
	case strings.Contains(lower, "sing"):
		return "sing-box"
	case strings.Contains(lower, "shadowrocket") || strings.Contains(lower, "rocket"):
		return "Shadowrocket"
	case strings.Contains(lower, "v2ray"):
		return "V2Ray"
	case strings.Contains(lower, "loon"):
		return "Loon"
	default:
		return "Clash"
	}
}

func validateWebhookURL(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return errors.New("webhook_url must be a valid URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errors.New("webhook_url must use https scheme")
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || host == "metadata.google.internal" {
		return errors.New("webhook_url cannot target local or metadata host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedSSRFIP(ip) {
			return errors.New("webhook_url cannot target loopback, private, link-local, or metadata IP")
		}
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if ips, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host); err == nil {
		for _, addr := range ips {
			if isBlockedSSRFIP(addr.IP) {
				return errors.New("webhook_url resolves to a forbidden private or loopback IP")
			}
		}
	}
	return nil
}

func isBlockedSSRFIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// CGNAT 100.64.0.0/10
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		// 169.254.0.0/16 cloud metadata / link-local
		if v4[0] == 169 && v4[1] == 254 {
			return true
		}
	}
	return false
}

func formatBytesHuman(b int64) string {
	if b < 0 {
		b = 0
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	return fmt.Sprintf("%.2f %s", float64(b)/float64(div), units[exp])
}
