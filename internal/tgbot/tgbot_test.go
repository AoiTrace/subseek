package tgbot

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/AoiTrace/subseek/internal/auth"
)

type testEncryptor struct {
	key []byte
}

func newTestEncryptor() *testEncryptor {
	key := sha256.Sum256([]byte("subseek-wt-m3-test-key"))
	return &testEncryptor{key: key[:]}
}

func (e *testEncryptor) Encrypt(plaintext string) (string, error) {
	block, err := aes.NewCipher(e.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return "enc:" + base64.StdEncoding.EncodeToString(sealed), nil
}

func (e *testEncryptor) Decrypt(ciphertext string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, "enc:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(e.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("short ciphertext")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	return string(plain), err
}

type recordedTGMsg struct {
	ChatID any    `json:"chat_id"`
	Text   string `json:"text"`
}

type fakeTGServer struct {
	server *httptest.Server
	mu     sync.Mutex
	sent   []recordedTGMsg
	polls  int
}

func newFakeTGServer(t *testing.T) *fakeTGServer {
	t.Helper()
	f := &fakeTGServer{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":999,"is_bot":true,"first_name":"Subseek","username":"subseek_test_bot"}}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var msg recordedTGMsg
			_ = json.NewDecoder(r.Body).Decode(&msg)
			f.mu.Lock()
			f.sent = append(f.sent, msg)
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"), strings.HasSuffix(r.URL.Path, "/deleteWebhook"), strings.HasSuffix(r.URL.Path, "/setWebhook"):
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			f.mu.Lock()
			f.polls++
			f.mu.Unlock()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(30 * time.Millisecond):
				_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			}
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeTGServer) messages() []recordedTGMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedTGMsg, len(f.sent))
	copy(out, f.sent)
	return out
}

func (f *fakeTGServer) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = nil
}

type fakeSMTP struct {
	mu   sync.Mutex
	sent []struct {
		To      string
		Subject string
		Body    string
	}
}

func (s *fakeSMTP) SendEmail(_ context.Context, to, subject, bodyText, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, struct {
		To      string
		Subject string
		Body    string
	}{To: to, Subject: subject, Body: bodyText})
	return nil
}

func (s *fakeSMTP) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

type fakeUsers struct {
	mu    sync.RWMutex
	users map[string]UserProfile
}

func (u *fakeUsers) GetUserProfile(_ context.Context, username string) (UserProfile, error) {
	u.mu.RLock()
	defer u.mu.RUnlock()
	p, ok := u.users[username]
	if !ok {
		return UserProfile{}, ErrNotFound
	}
	return p, nil
}

func (u *fakeUsers) GetUser(ctx context.Context, username string) (auth.User, error) {
	p, err := u.GetUserProfile(ctx, username)
	if err != nil {
		return auth.User{}, err
	}
	return auth.User{Username: p.Username, Role: p.Role, IsActive: p.IsActive}, nil
}

type fakePackages struct {
	mu   sync.Mutex
	list []UserPackageView
}

func (p *fakePackages) ListUserPackages(_ context.Context, username string) ([]UserPackageView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]UserPackageView, 0)
	for _, item := range p.list {
		if item.Username == username {
			out = append(out, item)
		}
	}
	return out, nil
}

func (p *fakePackages) ListActiveExpiringPackages(_ context.Context, maxDaysAhead int, now time.Time) ([]UserPackageView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cutoff := now.Add(time.Duration(maxDaysAhead) * 24 * time.Hour)
	out := make([]UserPackageView, 0)
	for _, item := range p.list {
		if item.Status == "active" && item.ExpiresAt != nil && item.ExpiresAt.After(now) && !item.ExpiresAt.After(cutoff) {
			out = append(out, item)
		}
	}
	return out, nil
}

func (p *fakePackages) ExtendUserPackage(_ context.Context, username string, userPackageID int64, durationDays int, trafficBytes int64) (*UserPackageView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.list {
		if p.list[i].ID == userPackageID && p.list[i].Username == username {
			base := time.Now().UTC()
			if p.list[i].ExpiresAt != nil && p.list[i].ExpiresAt.After(base) {
				base = *p.list[i].ExpiresAt
			}
			next := base.AddDate(0, 0, durationDays)
			p.list[i].ExpiresAt = &next
			p.list[i].TrafficLimitBytes += trafficBytes
			p.list[i].Status = "active"
			cp := p.list[i]
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

type fakeSubs struct{}

func (fakeSubs) ListUserSubscriptionLinks(_ context.Context, username string) ([]UserSubscriptionLink, error) {
	return []UserSubscriptionLink{
		{Name: "Clash 主订阅", Client: "Clash", URL: "https://sub.example.com/" + username + "/clash"},
		{Name: "sing-box", Client: "sing-box", URL: "https://sub.example.com/" + username + "/singbox"},
	}, nil
}

type fakeRedeem struct {
	mu      sync.Mutex
	calls   []string
	outcome RedeemOutcome
}

func (r *fakeRedeem) Redeem(_ context.Context, code, username string, _ int64) (RedeemOutcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, username+":"+code)
	if code == "BADCODE" {
		return RedeemOutcome{}, errors.New("redeem code not found")
	}
	return r.outcome, nil
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "tgbot_test.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`); err != nil {
		t.Fatalf("pragma: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func buildSignedInitData(botToken string, user WebAppUser, authDate time.Time) string {
	userJSON, _ := json.Marshal(user)
	vals := url.Values{}
	vals.Set("auth_date", strconv.FormatInt(authDate.Unix(), 10))
	vals.Set("query_id", "AAHdF6IQAAAAAN0XohDhrOrc")
	vals.Set("user", string(userJSON))

	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+vals.Get(k))
	}
	dataCheck := strings.Join(lines, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secretMAC.Write([]byte(botToken))
	checkMAC := hmac.New(sha256.New, secretMAC.Sum(nil))
	checkMAC.Write([]byte(dataCheck))
	vals.Set("hash", hex.EncodeToString(checkMAC.Sum(nil)))
	return vals.Encode()
}

func TestVerifyWebAppInitData(t *testing.T) {
	botToken := "123456:ABCDEF_secret_bot_token"
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	user := WebAppUser{ID: 424242, FirstName: "Alice", Username: "alice_tg"}

	valid := buildSignedInitData(botToken, user, now.Add(-10*time.Minute))
	verified, err := VerifyWebAppInitData(valid, botToken, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("expected valid initData, got err: %v", err)
	}
	if verified.User.ID != 424242 || verified.User.Username != "alice_tg" {
		t.Fatalf("unexpected user: %+v", verified.User)
	}

	// Tampered payload must be rejected.
	tampered := strings.Replace(valid, "alice_tg", "mallory", 1)
	if _, err := VerifyWebAppInitData(tampered, botToken, now, 24*time.Hour); !errors.Is(err, ErrInvalidInitData) {
		t.Fatalf("expected ErrInvalidInitData for tampered payload, got %v", err)
	}

	// Wrong bot token must be rejected.
	if _, err := VerifyWebAppInitData(valid, "999999:WRONG", now, 24*time.Hour); !errors.Is(err, ErrInvalidInitData) {
		t.Fatalf("expected ErrInvalidInitData for wrong token, got %v", err)
	}

	// Expired auth_date must be rejected.
	expired := buildSignedInitData(botToken, user, now.Add(-48*time.Hour))
	if _, err := VerifyWebAppInitData(expired, botToken, now, 24*time.Hour); !errors.Is(err, ErrExpiredInitData) {
		t.Fatalf("expected ErrExpiredInitData, got %v", err)
	}
}

func TestConfigEncryptionZeroWorkersAndLifecycle(t *testing.T) {
	db := openTestDB(t)
	tgSrv := newFakeTGServer(t)
	rawToken := "778899:SUPER_SECRET_BOT_TOKEN_XY"
	rawSecret := "my-webhook-secret-123456"

	svc, err := NewService(context.Background(), Deps{
		DB:               db,
		Encryptor:        newTestEncryptor(),
		TelegramAPIBase:  tgSrv.server.URL,
		ReminderInterval: 100 * time.Millisecond,
		PollErrorBackoff: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Stop()

	// Default disabled => strictly zero goroutines.
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if w := svc.ActiveWorkerCount(); w != 0 {
		t.Fatalf("expected 0 workers when disabled, got %d", w)
	}

	enabled := true
	mode := ModePolling
	remEnabled := true
	cfg, err := svc.UpdateConfig(context.Background(), UpdateBotConfigRequest{
		BotEnabled:      &enabled,
		BotMode:         &mode,
		BotToken:        &rawToken,
		WebhookSecret:   &rawSecret,
		ReminderEnabled: &remEnabled,
	})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if !cfg.TokenConfigured || strings.Contains(cfg.BotTokenMasked, "SUPER_SECRET") {
		t.Fatalf("expected masked token, got %q", cfg.BotTokenMasked)
	}

	// Verify DB never stores plaintext bot token or webhook secret.
	var encCol, secHash string
	if err := db.QueryRow(`SELECT bot_token_enc, webhook_secret_hash FROM tgbot_config WHERE id = 1`).Scan(&encCol, &secHash); err != nil {
		t.Fatalf("query tgbot_config: %v", err)
	}
	if strings.Contains(encCol, rawToken) || !strings.HasPrefix(encCol, "enc:") {
		t.Fatalf("bot token must be encrypted at rest, got %q", encCol)
	}
	if secHash == rawSecret || secHash != sha256Hex(rawSecret) {
		t.Fatalf("webhook secret must be stored as sha256 hash, got %q", secHash)
	}
	if !VerifyWebhookSecret(rawSecret, secHash) || VerifyWebhookSecret("wrong", secHash) {
		t.Fatalf("VerifyWebhookSecret check failed")
	}

	// Polling + reminder active => 2 workers.
	if w := svc.ActiveWorkerCount(); w != 2 {
		t.Fatalf("expected 2 workers when polling+reminder enabled, got %d", w)
	}

	// Disabling returns worker count strictly to 0.
	disabled := false
	if _, err := svc.UpdateConfig(context.Background(), UpdateBotConfigRequest{
		BotEnabled:      &disabled,
		ReminderEnabled: &disabled,
	}); err != nil {
		t.Fatalf("disable UpdateConfig: %v", err)
	}
	if w := svc.ActiveWorkerCount(); w != 0 {
		t.Fatalf("expected 0 workers after disable, got %d", w)
	}
}

func TestBotBindStartRedeemAndCommands(t *testing.T) {
	db := openTestDB(t)
	tgSrv := newFakeTGServer(t)
	redeem := &fakeRedeem{outcome: RedeemOutcome{Purpose: "renew", PackageName: "Pro Plan", DurationDays: 30}}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	exp := now.Add(5 * 24 * time.Hour)
	pkgs := &fakePackages{list: []UserPackageView{{
		ID: 1, Username: "alice", PackageID: 10, PackageName: "Pro Plan", Status: "active",
		TrafficLimitBytes: 100 << 30, TrafficUsedDown: 12 << 30, TrafficBilled: 12 << 30, Multiplier: 1.0, ExpiresAt: &exp,
	}}}

	svc, err := NewService(context.Background(), Deps{
		DB:              db,
		Encryptor:       newTestEncryptor(),
		Subscriptions:   fakeSubs{},
		Packages:        pkgs,
		Redeem:          redeem,
		TelegramAPIBase: tgSrv.server.URL,
		Clock:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Stop()

	enabled := true
	token := "123456:TESTTOKEN"
	_, err = svc.UpdateConfig(context.Background(), UpdateBotConfigRequest{BotEnabled: &enabled, BotToken: &token})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	bt, err := svc.CreateBindToken(context.Background(), "alice")
	if err != nil {
		t.Fatalf("CreateBindToken: %v", err)
	}

	// Ensure plaintext bind token is not persisted.
	var storedHash string
	if err := db.QueryRow(`SELECT token_hash FROM tgbot_bind_tokens LIMIT 1`).Scan(&storedHash); err != nil {
		t.Fatalf("query bind token hash: %v", err)
	}
	if storedHash == bt.Token || storedHash != sha256Hex(bt.Token) {
		t.Fatalf("bind token must be hashed")
	}

	// Bind via /bind <token>.
	updBind := Update{Message: &Message{From: &BotUser{ID: 10001, Username: "alice_tg", FirstName: "Alice"}, Text: "/bind " + bt.Token}}
	updBind.Message.Chat.ID = 10001
	if err := svc.ProcessUpdate(context.Background(), updBind); err != nil {
		t.Fatalf("ProcessUpdate /bind: %v", err)
	}

	// Reuse must fail.
	if _, err := svc.ConsumeBindToken(context.Background(), bt.Token, 20002, "bob_tg", "Bob"); !errors.Is(err, ErrInvalidBindToken) {
		t.Fatalf("expected ErrInvalidBindToken on reuse, got %v", err)
	}

	// /start <code> invokes RedeemExecutor.
	tgSrv.clear()
	updRedeem := Update{Message: &Message{From: &BotUser{ID: 10001, Username: "alice_tg"}, Text: "/start PROMO-2026"}}
	updRedeem.Message.Chat.ID = 10001
	if err := svc.ProcessUpdate(context.Background(), updRedeem); err != nil {
		t.Fatalf("ProcessUpdate /start redeem: %v", err)
	}
	if len(redeem.calls) != 1 || redeem.calls[0] != "alice:PROMO-2026" {
		t.Fatalf("unexpected redeem calls: %+v", redeem.calls)
	}
	if !strings.Contains(tgSrv.messages()[0].Text, "核销成功") {
		t.Fatalf("expected redeem success reply, got %s", tgSrv.messages()[0].Text)
	}

	// /traffic & /sub & /renew.
	tgSrv.clear()
	for _, cmd := range []string{"/traffic", "/sub", "/renew"} {
		upd := Update{Message: &Message{From: &BotUser{ID: 10001, Username: "alice_tg"}, Text: cmd}}
		upd.Message.Chat.ID = 10001
		if err := svc.ProcessUpdate(context.Background(), upd); err != nil {
			t.Fatalf("ProcessUpdate %s: %v", cmd, err)
		}
	}
	msgs := tgSrv.messages()
	if len(msgs) != 3 || !strings.Contains(msgs[0].Text, "Pro Plan") || !strings.Contains(msgs[1].Text, "clash") || !strings.Contains(msgs[2].Text, "续费申请已提交") {
		t.Fatalf("unexpected command replies: %+v", msgs)
	}
}

func TestExpiryRemindersDeduplicationAndRenewalWorkflow(t *testing.T) {
	db := openTestDB(t)
	tgSrv := newFakeTGServer(t)
	smtp := &fakeSMTP{}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	exp6d := now.Add(6*24*time.Hour + 12*time.Hour)
	exp2d := now.Add(2*24*time.Hour + 6*time.Hour)
	exp12h := now.Add(12 * time.Hour)
	exp30d := now.Add(30 * 24 * time.Hour)

	pkgs := &fakePackages{list: []UserPackageView{
		{ID: 1, Username: "alice", PackageID: 1, PackageName: "Plan-7d", Status: "active", ExpiresAt: &exp6d},
		{ID: 2, Username: "alice", PackageID: 1, PackageName: "Plan-3d", Status: "active", ExpiresAt: &exp2d},
		{ID: 3, Username: "alice", PackageID: 1, PackageName: "Plan-1d", Status: "active", ExpiresAt: &exp12h},
		{ID: 4, Username: "alice", PackageID: 1, PackageName: "Plan-30d", Status: "active", ExpiresAt: &exp30d},
	}}
	users := &fakeUsers{users: map[string]UserProfile{
		"alice": {Username: "alice", Email: "alice@example.com", Role: "user", IsActive: true},
		"admin": {Username: "admin", Email: "admin@example.com", Role: "admin", IsActive: true},
	}}

	svc, err := NewService(context.Background(), Deps{
		DB:              db,
		Encryptor:       newTestEncryptor(),
		Users:           users,
		Packages:        pkgs,
		SMTP:            smtp,
		TelegramAPIBase: tgSrv.server.URL,
		Clock:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Stop()

	enabled := true
	token := "123456:TESTTOKEN"
	_, _ = svc.UpdateConfig(context.Background(), UpdateBotConfigRequest{BotEnabled: &enabled, BotToken: &token})
	bt, _ := svc.CreateBindToken(context.Background(), "alice")
	_, _ = svc.ConsumeBindToken(context.Background(), bt.Token, 5555, "alice_tg", "Alice")

	// First scan should trigger exactly 3 reminders (7d, 3d, 1d) over BOTH TG & SMTP.
	rep1, err := svc.RunExpiryReminderScan(context.Background(), now)
	if err != nil {
		t.Fatalf("RunExpiryReminderScan 1: %v", err)
	}
	if rep1.Triggered != 3 || rep1.TGSent != 3 || rep1.SMTPSent != 3 {
		t.Fatalf("unexpected first scan report: %+v", rep1)
	}

	// Second scan in same cycle must skip all 3 (zero duplicate notifications).
	rep2, err := svc.RunExpiryReminderScan(context.Background(), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("RunExpiryReminderScan 2: %v", err)
	}
	if rep2.Triggered != 0 || rep2.Skipped != 3 || smtp.count() != 3 {
		t.Fatalf("expected full dedup on second scan, got %+v smtp=%d", rep2, smtp.count())
	}

	// Create and approve renewal request -> double approve rejected.
	rr, err := svc.CreateRenewalRequest(context.Background(), "alice", 3, "Plan-1d", 30, "please renew", "mini_app")
	if err != nil {
		t.Fatalf("CreateRenewalRequest: %v", err)
	}
	approved, err := svc.ApproveRenewalRequest(context.Background(), rr.ID, "admin", 30, "", "ok")
	if err != nil || approved.Status != RenewalApproved {
		t.Fatalf("ApproveRenewalRequest failed: %+v %v", approved, err)
	}
	if _, err := svc.ApproveRenewalRequest(context.Background(), rr.ID, "admin", 30, "", "dup"); !errors.Is(err, ErrRenewalAlreadyDone) {
		t.Fatalf("expected ErrRenewalAlreadyDone, got %v", err)
	}
	if smtp.count() != 4 {
		t.Fatalf("expected decision email after approval, smtp count=%d", smtp.count())
	}
}

func TestAnnouncementPackageIsolationGFWAndHTTP(t *testing.T) {
	db := openTestDB(t)
	tgSrv := newFakeTGServer(t)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	pkgs := &fakePackages{list: []UserPackageView{
		{ID: 1, Username: "alice", PackageID: 101, PackageName: "HK VIP", Status: "active"},
		{ID: 2, Username: "bob", PackageID: 202, PackageName: "JP Basic", Status: "active"},
	}}
	users := &fakeUsers{users: map[string]UserProfile{
		"admin": {Username: "admin", Role: "admin", IsActive: true},
		"alice": {Username: "alice", Role: "user", IsActive: true},
		"bob":   {Username: "bob", Role: "user", IsActive: true},
	}}

	svc, err := NewService(context.Background(), Deps{
		DB:              db,
		Encryptor:       newTestEncryptor(),
		Users:           users,
		Packages:        pkgs,
		Subscriptions:   fakeSubs{},
		TelegramAPIBase: tgSrv.server.URL,
		Clock:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Stop()

	enabled := true
	token := "123456:HTTPTOKEN"
	secret := "wh-secret-999"
	chatID := "-1001234567890"
	_, _ = svc.UpdateConfig(context.Background(), UpdateBotConfigRequest{
		BotEnabled: &enabled, BotToken: &token, WebhookSecret: &secret, BroadcastChatID: &chatID,
	})
	btAlice, _ := svc.CreateBindToken(context.Background(), "alice")
	_, _ = svc.ConsumeBindToken(context.Background(), btAlice.Token, 1111, "alice_tg", "Alice")
	btBob, _ := svc.CreateBindToken(context.Background(), "bob")
	_, _ = svc.ConsumeBindToken(context.Background(), btBob.Token, 2222, "bob_tg", "Bob")

	// Global announcement.
	_, err = svc.CreateAnnouncement(context.Background(), AnnouncementRequest{
		Title: "Global Maintenance", Content: "Window 02:00 UTC", Scope: ScopeAll, Category: CategoryMaintenance,
	}, "admin")
	if err != nil {
		t.Fatalf("CreateAnnouncement global: %v", err)
	}

	// Targeted package 101 announcement (alice ONLY, bob MUST NOT see it).
	tgSrv.clear()
	_, err = svc.CreateAnnouncement(context.Background(), AnnouncementRequest{
		Title: "HK VIP Upgrade", Content: "Only for pkg 101", Scope: ScopePackages, TargetPackageIDs: []int64{101},
		Category: CategoryPromo, Pinned: true, PushTGBoundUsers: true,
	}, "admin")
	if err != nil {
		t.Fatalf("CreateAnnouncement targeted: %v", err)
	}
	// TG push should go only to alice (1111), NOT bob (2222).
	for _, m := range tgSrv.messages() {
		if fmt.Sprint(m.ChatID) == "2222" {
			t.Fatalf("bob received targeted announcement for package 101!")
		}
	}

	// GFW blocked announcement targeting package 101.
	tgSrv.clear()
	gfwAnn, err := svc.PublishGFWAnnouncement(context.Background(), GFWEvent{
		NodeKey:            "hk-1:443",
		NodeName:           "HK-Edge-01",
		Host:               "203.0.113.10",
		Port:               443,
		Status:             "blocked",
		AffectedPackageIDs: []int64{101},
		Sources:            []string{"ct-sh", "cu-bj"},
		Detail:             "TCP timeout across 2 carriers",
	})
	if err != nil || gfwAnn.Category != CategoryGFWBlocked || !gfwAnn.Pinned {
		t.Fatalf("PublishGFWAnnouncement failed: %+v %v", gfwAnn, err)
	}
	if strings.Contains(gfwAnn.Title, "203.0.113.10") || strings.Contains(gfwAnn.Content, "203.0.113.10") || strings.Contains(gfwAnn.Content, ":443") {
		t.Fatalf("GFW announcement leaked real host/port: title=%q content=%q", gfwAnn.Title, gfwAnn.Content)
	}
	// Channel + Alice pushed (2 messages), Bob NOT pushed, and no message leaks real IP.
	if len(tgSrv.messages()) != 2 {
		t.Fatalf("expected 2 TG messages (channel + alice), got %d: %+v", len(tgSrv.messages()), tgSrv.messages())
	}
	for _, m := range tgSrv.messages() {
		if strings.Contains(m.Text, "203.0.113.10") || strings.Contains(m.Text, ":443") {
			t.Fatalf("TG push leaked real host/port: %q", m.Text)
		}
	}

	// When NodeName is omitted and NodeKey is raw IP:port, IP must be masked.
	gfwMasked, err := svc.PublishGFWAnnouncement(context.Background(), GFWEvent{
		NodeKey: "198.51.100.77:8443",
		Host:    "198.51.100.77",
		Port:    8443,
		Status:  "blocked",
		Detail:  "Probe failed on 198.51.100.77:8443",
	})
	if err != nil {
		t.Fatalf("PublishGFWAnnouncement masked fallback failed: %v", err)
	}
	if strings.Contains(gfwMasked.Title, "198.51.100.77") || strings.Contains(gfwMasked.Content, "198.51.100.77") || !strings.Contains(gfwMasked.Title, "198.51.*.*") {
		t.Fatalf("expected masked IP in fallback GFW announcement, got title=%q content=%q", gfwMasked.Title, gfwMasked.Content)
	}
	// Clean up global GFW announcement so visibility assertion below stays exact.
	_ = svc.DeleteAnnouncement(context.Background(), gfwMasked.ID)

	// Strict HTTP route isolation check.
	tokenStore := auth.NewTokenStore(time.Hour)
	bobTok, _, _ := tokenStore.Issue("bob")
	aliceTok, _, _ := tokenStore.Issue("alice")
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, tokenStore, users)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Webhook rejects missing/wrong secret.
	reqBad, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/public/tg/webhook", bytes.NewBufferString(`{"update_id":1}`))
	reqBad.Header.Set("X-Telegram-Bot-Api-Secret-Token", "bad")
	respBad, _ := http.DefaultClient.Do(reqBad)
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad webhook secret, got %d", respBad.StatusCode)
	}

	// Bob gets ONLY global announcement.
	reqBob, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/user/announcements", nil)
	reqBob.Header.Set(auth.AuthHeader, bobTok)
	respBob, _ := http.DefaultClient.Do(reqBob)
	var bobData struct {
		Announcements []Announcement `json:"announcements"`
	}
	_ = json.NewDecoder(respBob.Body).Decode(&bobData)
	_ = respBob.Body.Close()
	if len(bobData.Announcements) != 1 || bobData.Announcements[0].Title != "Global Maintenance" {
		t.Fatalf("bob saw forbidden package-targeted announcements: %+v", bobData.Announcements)
	}

	// Alice sees all 3 (global + HK VIP Upgrade + GFW blocked).
	reqAlice, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/user/announcements", nil)
	reqAlice.Header.Set(auth.AuthHeader, aliceTok)
	respAlice, _ := http.DefaultClient.Do(reqAlice)
	var aliceData struct {
		Announcements []Announcement `json:"announcements"`
	}
	_ = json.NewDecoder(respAlice.Body).Decode(&aliceData)
	_ = respAlice.Body.Close()
	if len(aliceData.Announcements) != 3 {
		t.Fatalf("expected alice to see 3 announcements, got %d", len(aliceData.Announcements))
	}

	// Mini App HMAC auth -> Bearer session token -> dashboard.
	initData := buildSignedInitData(token, WebAppUser{ID: 1111, FirstName: "Alice", Username: "alice_tg"}, now)
	authResp, err := http.Post(srv.URL+"/api/tg-app/auth", "application/json", bytes.NewBufferString(fmt.Sprintf(`{"init_data":%q}`, initData)))
	if err != nil || authResp.StatusCode != http.StatusOK {
		t.Fatalf("mini app auth failed: %v status=%v", err, authResp)
	}
	var authBody struct {
		Bound bool   `json:"bound"`
		Token string `json:"token"`
	}
	_ = json.NewDecoder(authResp.Body).Decode(&authBody)
	_ = authResp.Body.Close()
	if !authBody.Bound || !strings.HasPrefix(authBody.Token, "tga_") {
		t.Fatalf("unexpected mini app auth body: %+v", authBody)
	}

	dashReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/tg-app/dashboard", nil)
	dashReq.Header.Set("Authorization", "Bearer "+authBody.Token)
	dashResp, err := http.DefaultClient.Do(dashReq)
	if err != nil {
		t.Fatalf("mini app dashboard request failed: %v", err)
	}
	defer dashResp.Body.Close()
	if dashResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on mini app dashboard, got %d", dashResp.StatusCode)
	}

	// IDOR check: Bob MUST be rejected when trying to open a renewal request for Alice's user_package_id=1.
	if _, err := svc.CreateRenewalRequest(context.Background(), "bob", 1, "Spoofed HK VIP", 30, "idor attempt", "mini_app"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for cross-user user_package_id, got %v", err)
	}
	idorReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/user/renewals",
		bytes.NewBufferString(`{"user_package_id":1,"package_name":"Spoofed HK VIP","requested_days":30}`))
	idorReq.Header.Set(auth.AuthHeader, bobTok)
	idorResp, err := http.DefaultClient.Do(idorReq)
	if err != nil {
		t.Fatalf("idor renewal request failed: %v", err)
	}
	_ = idorResp.Body.Close()
	if idorResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for cross-user renewal request, got %d", idorResp.StatusCode)
	}
}

func TestWebhookURLSSRFValidation(t *testing.T) {
	db := openTestDB(t)
	// Empty TelegramAPIBase => production strict HTTPS + non-private enforcement.
	svc, err := NewService(context.Background(), Deps{
		DB:        db,
		Encryptor: newTestEncryptor(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Stop()

	badURLs := []string{
		"http://panel.example.com/api/public/tg/webhook",
		"https://127.0.0.1/api/public/tg/webhook",
		"https://[::1]/api/public/tg/webhook",
		"https://10.0.0.5/api/public/tg/webhook",
		"https://172.16.0.10/api/public/tg/webhook",
		"https://192.168.1.1/api/public/tg/webhook",
		"https://169.254.169.254/latest/meta-data",
		"https://100.64.0.1/webhook",
		"https://localhost/webhook",
		"https://metadata.google.internal/computeMetadata/v1/",
	}
	for _, u := range badURLs {
		wh := u
		if _, err := svc.UpdateConfig(context.Background(), UpdateBotConfigRequest{WebhookURL: &wh}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("expected SSRF rejection for webhook_url=%q, got %v", u, err)
		}
	}

	valid := "https://panel.example.com/api/public/tg/webhook"
	cfg, err := svc.UpdateConfig(context.Background(), UpdateBotConfigRequest{WebhookURL: &valid})
	if err != nil || cfg.WebhookURL != valid {
		t.Fatalf("expected valid https webhook URL to be accepted, got cfg=%+v err=%v", cfg, err)
	}
}
