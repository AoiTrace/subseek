package tgbot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"
)

// RunExpiryReminderScan checks active user_packages matching the configured 7/3/1 day
// windows and dispatches deduplicated TG + SMTP dual-channel reminders.
func (s *Service) RunExpiryReminderScan(ctx context.Context, now time.Time) (ReminderScanReport, error) {
	if now.IsZero() {
		now = s.now()
	}
	nowUTC := now.UTC()
	cfg, token, err := s.loadConfigWithToken(ctx)
	if err != nil {
		return ReminderScanReport{}, err
	}
	tiers := normalizeReminderDays(cfg.ReminderDays)
	maxDays := tiers[0]

	pkgs, err := s.listActiveExpiringPackages(ctx, maxDays, nowUTC)
	if err != nil {
		return ReminderScanReport{}, err
	}

	var report ReminderScanReport
	report.Scanned = len(pkgs)

	for _, pkg := range pkgs {
		if pkg.Status != "active" || pkg.ExpiresAt == nil {
			continue
		}
		remaining := pkg.ExpiresAt.UTC().Sub(nowUTC)
		if remaining <= 0 {
			continue
		}
		daysBefore := matchReminderTier(remaining, tiers)
		if daysBefore == 0 {
			continue
		}
		snapshot := pkg.ExpiresAt.UTC().Format(time.RFC3339)

		// Atomic deduplication lock via UNIQUE(user_package_id, days_before, expires_at_snapshot).
		res, err := s.db.ExecContext(ctx, `
			INSERT OR IGNORE INTO tgbot_expiry_reminders (
				user_package_id, days_before, expires_at_snapshot, username, sent_at
			) VALUES (?, ?, ?, ?, ?)
		`, pkg.ID, daysBefore, snapshot, pkg.Username, formatDBTime(nowUTC))
		if err != nil {
			report.Errors++
			continue
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			report.Skipped++
			continue
		}
		reminderID, _ := res.LastInsertId()
		report.Triggered++

		pkgName := pkg.PackageName
		if pkgName == "" {
			pkgName = fmt.Sprintf("套餐 #%d", pkg.PackageID)
		}
		remHours := int(remaining.Hours())
		if remHours < 1 {
			remHours = 1
		}
		expireDate := pkg.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC")

		var (
			tgSent   bool
			tgErrMsg string
			smtpSent bool
			smtpErr  string
		)

		// Channel 1: Telegram direct message if user is bound and bot is enabled.
		if cfg.BotEnabled && token != "" {
			if binding, bErr := s.GetBindingByUsername(ctx, pkg.Username); bErr == nil {
				text := fmt.Sprintf(
					"⏰ <b>套餐即将到期提醒（剩余 ≤ %d 天）</b>\n\n"+
						"账号：<code>%s</code>\n"+
						"套餐：<b>%s</b>\n"+
						"到期时间：%s（约 %d 小时后）\n\n"+
						"请点击下方按钮一键申请续费或打开 Mini App 自助核销兑换码。",
					daysBefore,
					html.EscapeString(pkg.Username),
					html.EscapeString(pkgName),
					expireDate,
					remHours,
				)
				rows := [][]InlineKeyboardButton{
					{{Text: "🔄 一键申请续费", CallbackData: fmt.Sprintf("renew:%d", pkg.ID)}},
				}
				if mini := s.effectiveMiniAppURL(ctx); mini != "" {
					rows = append(rows, []InlineKeyboardButton{{Text: "📱 打开 Mini App", WebApp: &WebAppInfo{URL: mini}}})
				}
				if sendErr := s.client.SendMessage(ctx, token, SendMessageRequest{
					ChatID:      binding.TGUserID,
					Text:        text,
					ParseMode:   "HTML",
					ReplyMarkup: &InlineKeyboardMarkup{InlineKeyboard: rows},
				}); sendErr != nil {
					tgErrMsg = sendErr.Error()
					report.Errors++
				} else {
					tgSent = true
					report.TGSent++
				}
			} else if !errors.Is(bErr, ErrNotBound) {
				tgErrMsg = bErr.Error()
			}
		}

		// Channel 2: SMTP email if user has email configured and SMTPSender is wired.
		if s.smtp != nil {
			if profile, pErr := s.getUserProfile(ctx, pkg.Username); pErr == nil && strings.TrimSpace(profile.Email) != "" {
				subject := fmt.Sprintf("[Subseek] 您的套餐「%s」将在 %d 天内到期", pkgName, daysBefore)
				plain := fmt.Sprintf(
					"您好 %s，\n\n您的套餐「%s」将于 %s 到期（剩余约 %d 小时，命中 %d 天提醒档位）。\n请及时登录面板或 Telegram Mini App 申请续费或使用兑换码续期。\n\n—— Subseek",
					pkg.Username, pkgName, expireDate, remHours, daysBefore,
				)
				htmlBody := buildExpiryEmailHTML(pkg.Username, pkgName, expireDate, daysBefore, remHours, s.effectiveMiniAppURL(ctx))
				if sendErr := s.smtp.SendEmail(ctx, strings.TrimSpace(profile.Email), subject, plain, htmlBody); sendErr != nil {
					smtpErr = sendErr.Error()
					report.Errors++
				} else {
					smtpSent = true
					report.SMTPSent++
				}
			}
		}

		_, _ = s.db.ExecContext(ctx, `
			UPDATE tgbot_expiry_reminders
			SET tg_sent = ?, tg_error = ?, smtp_sent = ?, smtp_error = ?, sent_at = ?
			WHERE id = ?
		`, boolInt(tgSent), tgErrMsg, boolInt(smtpSent), smtpErr, formatDBTime(nowUTC), reminderID)
	}

	return report, nil
}

// matchReminderTier picks the smallest configured tier (e.g. 1, 3, 7) that covers remaining duration.
// Example with tiers [7, 3, 1]: 6.5d -> 7, 2.5d -> 3, 0.5d -> 1, 9.0d -> 0.
func matchReminderTier(remaining time.Duration, sortedDescTiers []int) int {
	if remaining <= 0 || len(sortedDescTiers) == 0 {
		return 0
	}
	matched := 0
	for _, tier := range sortedDescTiers {
		if remaining <= time.Duration(tier)*24*time.Hour {
			matched = tier
		}
	}
	return matched
}

func (s *Service) listActiveExpiringPackages(ctx context.Context, maxDaysAhead int, now time.Time) ([]UserPackageView, error) {
	if s.packages != nil {
		return s.packages.ListActiveExpiringPackages(ctx, maxDaysAhead, now)
	}
	cutoff := now.UTC().Add(time.Duration(maxDaysAhead) * 24 * time.Hour)
	rows, err := s.db.QueryContext(ctx, `
		SELECT up.id, up.username, up.package_id, p.name, up.label, up.status,
		       CASE WHEN up.traffic_limit_bytes > 0 THEN up.traffic_limit_bytes ELSE p.traffic_limit_bytes END,
		       up.traffic_used_up, up.traffic_used_down, up.traffic_billed,
		       CASE WHEN p.billing_direction = 'both' THEN 2.0 ELSE 1.0 END,
		       CASE WHEN up.speed_override_mbps >= 0 THEN up.speed_override_mbps ELSE p.speed_limit_mbps END,
		       up.sub_short_code, up.started_at, up.expires_at
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.status = 'active' AND up.expires_at IS NOT NULL
		ORDER BY up.expires_at ASC
	`)
	if err != nil {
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
		if v.ExpiresAt != nil && v.ExpiresAt.After(now) && !v.ExpiresAt.After(cutoff) {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// ListExpiryReminders returns recent reminder delivery audit logs.
func (s *Service) ListExpiryReminders(ctx context.Context, limit int) ([]ExpiryReminderRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_package_id, days_before, expires_at_snapshot, username,
		       tg_sent, tg_error, smtp_sent, smtp_error, sent_at
		FROM tgbot_expiry_reminders
		ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ExpiryReminderRecord, 0)
	for rows.Next() {
		var (
			rec      ExpiryReminderRecord
			tgSent   int
			smtpSent int
			sentRaw  sql.NullString
		)
		if err := rows.Scan(
			&rec.ID, &rec.UserPackageID, &rec.DaysBefore, &rec.ExpiresAtSnapshot, &rec.Username,
			&tgSent, &rec.TGError, &smtpSent, &rec.SMTPError, &sentRaw,
		); err != nil {
			return nil, err
		}
		rec.TGSent = tgSent != 0
		rec.SMTPSent = smtpSent != 0
		rec.SentAt = parseDBTimePtr(sentRaw)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// CreateRenewalRequest creates a pending renewal ticket and notifies admins if configured.
func (s *Service) CreateRenewalRequest(ctx context.Context, username string, userPackageID int64, packageName string, requestedDays int, note, source string) (RenewalRequest, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return RenewalRequest{}, fmt.Errorf("%w: username is required", ErrInvalidInput)
	}
	if requestedDays <= 0 {
		requestedDays = 30
	}
	if requestedDays > 3650 {
		requestedDays = 3650
	}
	if source == "" {
		source = "mini_app"
	}
	packageName = strings.TrimSpace(packageName)
	if userPackageID > 0 {
		owned, resolvedName, err := s.verifyUserPackageOwnership(ctx, username, userPackageID)
		if err != nil {
			return RenewalRequest{}, err
		}
		if !owned {
			return RenewalRequest{}, fmt.Errorf("%w: user_package_id does not belong to user", ErrInvalidInput)
		}
		if packageName == "" {
			packageName = resolvedName
		}
	}
	nowStr := formatDBTime(s.now())
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO tgbot_renewal_requests (
			username, user_package_id, package_name, requested_days, note, source, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, username, userPackageID, packageName, requestedDays, strings.TrimSpace(note), source, RenewalPending, nowStr, nowStr)
	if err != nil {
		return RenewalRequest{}, err
	}
	id, _ := res.LastInsertId()
	req, err := s.GetRenewalRequest(ctx, id)
	if err != nil {
		return RenewalRequest{}, err
	}
	s.notifyAdminNewRenewal(ctx, req)
	return req, nil
}

func (s *Service) verifyUserPackageOwnership(ctx context.Context, username string, userPackageID int64) (bool, string, error) {
	if s.packages != nil {
		pkgs, err := s.packages.ListUserPackages(ctx, username)
		if err != nil {
			return false, "", err
		}
		for _, p := range pkgs {
			if p.ID == userPackageID {
				return true, p.PackageName, nil
			}
		}
		return false, "", nil
	}
	var pkgName sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT p.name
		FROM user_packages up
		LEFT JOIN packages p ON p.id = up.package_id
		WHERE up.id = ? AND up.username = ?
	`, userPackageID, username).Scan(&pkgName)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return true, "", nil
		}
		return false, "", err
	}
	return true, pkgName.String, nil
}

func (s *Service) notifyAdminNewRenewal(ctx context.Context, req RenewalRequest) {
	cfg, token, err := s.loadConfigWithToken(ctx)
	if err != nil || !cfg.BotEnabled || token == "" || cfg.BroadcastChatID == "" {
		return
	}
	text := fmt.Sprintf(
		"📩 <b>新的续费申请 #%d</b>\n用户：<code>%s</code>\n套餐：%s\n申请天数：%d 天\n来源：%s\n备注：%s",
		req.ID,
		html.EscapeString(req.Username),
		html.EscapeString(req.PackageName),
		req.RequestedDays,
		html.EscapeString(req.Source),
		html.EscapeString(req.Note),
	)
	markup := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineKeyboardButton{
			{
				{Text: "✅ 批准续费", CallbackData: fmt.Sprintf("admin:approve:%d", req.ID)},
				{Text: "🚫 驳回", CallbackData: fmt.Sprintf("admin:reject:%d", req.ID)},
			},
		},
	}
	_ = s.client.SendMessage(ctx, token, SendMessageRequest{
		ChatID:      cfg.BroadcastChatID,
		Text:        text,
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
}

// GetRenewalRequest fetches a single renewal request.
func (s *Service) GetRenewalRequest(ctx context.Context, id int64) (RenewalRequest, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, username, user_package_id, package_name, requested_days, note, source, status,
		       redeem_code, admin_note, processed_by, processed_at, created_at, updated_at
		FROM tgbot_renewal_requests WHERE id = ?
	`, id)
	return scanRenewalRequest(row)
}

func scanRenewalRequest(scanner interface{ Scan(...any) error }) (RenewalRequest, error) {
	var (
		r          RenewalRequest
		procRaw    sql.NullString
		createdRaw string
		updatedRaw string
	)
	err := scanner.Scan(
		&r.ID, &r.Username, &r.UserPackageID, &r.PackageName, &r.RequestedDays,
		&r.Note, &r.Source, &r.Status, &r.RedeemCode, &r.AdminNote, &r.ProcessedBy,
		&procRaw, &createdRaw, &updatedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RenewalRequest{}, ErrNotFound
	}
	if err != nil {
		return RenewalRequest{}, err
	}
	r.ProcessedAt = parseDBTimePtr(procRaw)
	r.CreatedAt = parseDBTime(createdRaw)
	r.UpdatedAt = parseDBTime(updatedRaw)
	return r, nil
}

// ListRenewalRequests lists renewal requests optionally filtered by username and/or status.
func (s *Service) ListRenewalRequests(ctx context.Context, username, status string, limit int) ([]RenewalRequest, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var clauses []string
	var args []any
	if u := strings.TrimSpace(username); u != "" {
		clauses = append(clauses, "username = ?")
		args = append(args, u)
	}
	if st := strings.TrimSpace(status); st != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, st)
	}
	q := `SELECT id, username, user_package_id, package_name, requested_days, note, source, status,
	             redeem_code, admin_note, processed_by, processed_at, created_at, updated_at
	      FROM tgbot_renewal_requests`
	if len(clauses) > 0 {
		q += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	q += ` ORDER BY CASE WHEN status = 'pending' THEN 0 ELSE 1 END, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RenewalRequest, 0)
	for rows.Next() {
		r, err := scanRenewalRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ApproveRenewalRequest atomically approves a pending renewal ticket, extends the user's package
// (or redeems a supplied redeemCode), and notifies the user via TG + SMTP.
func (s *Service) ApproveRenewalRequest(ctx context.Context, id int64, adminUsername string, durationDays int, redeemCode, adminNote string) (RenewalRequest, error) {
	req, err := s.GetRenewalRequest(ctx, id)
	if err != nil {
		return RenewalRequest{}, err
	}
	if req.Status != RenewalPending {
		return RenewalRequest{}, ErrRenewalAlreadyDone
	}
	if durationDays <= 0 {
		durationDays = req.RequestedDays
	}
	if durationDays <= 0 {
		durationDays = 30
	}
	nowStr := formatDBTime(s.now())
	redeemCode = strings.TrimSpace(redeemCode)

	// Transition atomically first to prevent duplicate extensions under concurrent clicks.
	res, err := s.db.ExecContext(ctx, `
		UPDATE tgbot_renewal_requests
		SET status = ?, redeem_code = ?, admin_note = ?, processed_by = ?, processed_at = ?, updated_at = ?
		WHERE id = ? AND status = ?
	`, RenewalApproved, redeemCode, strings.TrimSpace(adminNote), strings.TrimSpace(adminUsername), nowStr, nowStr, id, RenewalPending)
	if err != nil {
		return RenewalRequest{}, err
	}
	if affected, _ := res.RowsAffected(); affected != 1 {
		return RenewalRequest{}, ErrRenewalAlreadyDone
	}

	var execErr error
	if redeemCode != "" && s.redeem != nil {
		_, execErr = s.redeem.Redeem(ctx, redeemCode, req.Username, req.UserPackageID)
	} else if req.UserPackageID > 0 {
		_, execErr = s.extendUserPackage(ctx, req.Username, req.UserPackageID, durationDays, 0)
	}
	if execErr != nil {
		// Revert status so admin can inspect/retry safely.
		_, _ = s.db.ExecContext(ctx, `
			UPDATE tgbot_renewal_requests
			SET status = ?, processed_by = '', processed_at = NULL, updated_at = ?
			WHERE id = ?
		`, RenewalPending, formatDBTime(s.now()), id)
		return RenewalRequest{}, execErr
	}

	updated, err := s.GetRenewalRequest(ctx, id)
	if err != nil {
		return RenewalRequest{}, err
	}
	s.notifyUserRenewalDecision(ctx, updated, durationDays)
	return updated, nil
}

// RejectRenewalRequest atomically rejects a pending renewal ticket and notifies the user via TG + SMTP.
func (s *Service) RejectRenewalRequest(ctx context.Context, id int64, adminUsername, adminNote string) (RenewalRequest, error) {
	nowStr := formatDBTime(s.now())
	res, err := s.db.ExecContext(ctx, `
		UPDATE tgbot_renewal_requests
		SET status = ?, admin_note = ?, processed_by = ?, processed_at = ?, updated_at = ?
		WHERE id = ? AND status = ?
	`, RenewalRejected, strings.TrimSpace(adminNote), strings.TrimSpace(adminUsername), nowStr, nowStr, id, RenewalPending)
	if err != nil {
		return RenewalRequest{}, err
	}
	if affected, _ := res.RowsAffected(); affected != 1 {
		if _, gErr := s.GetRenewalRequest(ctx, id); errors.Is(gErr, ErrNotFound) {
			return RenewalRequest{}, ErrNotFound
		}
		return RenewalRequest{}, ErrRenewalAlreadyDone
	}
	updated, err := s.GetRenewalRequest(ctx, id)
	if err != nil {
		return RenewalRequest{}, err
	}
	s.notifyUserRenewalDecision(ctx, updated, 0)
	return updated, nil
}

func (s *Service) extendUserPackage(ctx context.Context, username string, userPackageID int64, durationDays int, trafficBytes int64) (*UserPackageView, error) {
	if s.packages != nil {
		return s.packages.ExtendUserPackage(ctx, username, userPackageID, durationDays, trafficBytes)
	}
	var (
		status     string
		expiresRaw sql.NullString
		limitBytes int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT status, expires_at, traffic_limit_bytes
		FROM user_packages WHERE id = ? AND username = ?
	`, userPackageID, username).Scan(&status, &expiresRaw, &limitBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	base := s.now()
	if exp := parseDBTimePtr(expiresRaw); exp != nil && exp.After(base) {
		base = *exp
	}
	newExp := base.AddDate(0, 0, durationDays)
	newStatus := status
	if newStatus == "expired" || newStatus == "exhausted" {
		newStatus = "active"
	}
	newLimit := limitBytes
	if trafficBytes > 0 {
		newLimit += trafficBytes
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE user_packages
		SET status = ?, expires_at = ?, traffic_limit_bytes = ?, credentials_synced = 0, updated_at = ?
		WHERE id = ? AND username = ?
	`, newStatus, newExp.UTC().Format("2006-01-02 15:04:05"), newLimit, formatDBTime(s.now()), userPackageID, username)
	if err != nil {
		return nil, err
	}
	return &UserPackageView{ID: userPackageID, Username: username, Status: newStatus, ExpiresAt: &newExp}, nil
}

func (s *Service) notifyUserRenewalDecision(ctx context.Context, req RenewalRequest, grantedDays int) {
	approved := req.Status == RenewalApproved
	title := "续费申请已驳回"
	if approved {
		title = "续费申请已批准"
	}
	detail := fmt.Sprintf("工单 #%d（套餐：%s）", req.ID, req.PackageName)
	if approved && grantedDays > 0 {
		detail += fmt.Sprintf(" 已为您延长 %d 天", grantedDays)
	}
	if req.AdminNote != "" {
		detail += "\n管理员备注：" + req.AdminNote
	}

	if cfg, token, err := s.loadConfigWithToken(ctx); err == nil && cfg.BotEnabled && token != "" {
		if binding, bErr := s.GetBindingByUsername(ctx, req.Username); bErr == nil {
			icon := "🚫"
			if approved {
				icon = "✅"
			}
			_ = s.client.SendMessage(ctx, token, SendMessageRequest{
				ChatID:    binding.TGUserID,
				Text:      fmt.Sprintf("%s <b>%s</b>\n%s", icon, html.EscapeString(title), html.EscapeString(detail)),
				ParseMode: "HTML",
			})
		}
	}
	if s.smtp != nil {
		if profile, pErr := s.getUserProfile(ctx, req.Username); pErr == nil && strings.TrimSpace(profile.Email) != "" {
			_ = s.smtp.SendEmail(ctx, profile.Email, "[Subseek] "+title, detail, fmt.Sprintf("<p><strong>%s</strong></p><p>%s</p>", html.EscapeString(title), html.EscapeString(detail)))
		}
	}
}

func buildExpiryEmailHTML(username, pkgName, expireDate string, daysBefore, remHours int, miniAppURL string) string {
	btn := ""
	if miniAppURL != "" {
		btn = fmt.Sprintf(`<p style="margin-top:20px;"><a href="%s" style="background:#d97757;color:#fff;padding:10px 18px;border-radius:8px;text-decoration:none;display:inline-block;">前往自助续费</a></p>`, html.EscapeString(miniAppURL))
	}
	return fmt.Sprintf(
		`<div style="font-family:system-ui,-apple-system,sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e5e7eb;border-radius:12px;">
			<h2 style="margin:0 0 12px;color:#111827;">套餐即将到期提醒</h2>
			<p style="color:#374151;">您好 <strong>%s</strong>，您的套餐 <strong>%s</strong> 命中了 <strong>%d 天</strong> 到期提醒。</p>
			<p style="color:#374151;background:#fef3c7;padding:10px 14px;border-radius:8px;">到期时间：<strong>%s</strong>（约 %d 小时后）</p>
			<p style="color:#6b7280;font-size:13px;">为避免服务中断，请及时联系管理员续费或使用兑换码自助续期。</p>
			%s
		</div>`,
		html.EscapeString(username),
		html.EscapeString(pkgName),
		daysBefore,
		html.EscapeString(expireDate),
		remHours,
		btn,
	)
}
