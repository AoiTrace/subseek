package tgbot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"strings"
)

var allowedScopes = map[string]struct{}{
	ScopeAll:      {},
	ScopePackages: {},
}

var allowedCategories = map[string]struct{}{
	CategoryGeneral:      {},
	CategoryMaintenance:  {},
	CategoryGFWBlocked:   {},
	CategoryGFWRecovered: {},
	CategoryPromo:        {},
}

func normalizeAnnouncementReq(req *AnnouncementRequest) error {
	req.Title = strings.TrimSpace(req.Title)
	req.Content = strings.TrimSpace(req.Content)
	if req.Title == "" || req.Content == "" {
		return fmt.Errorf("%w: title and content are required", ErrInvalidInput)
	}
	req.Scope = strings.ToLower(strings.TrimSpace(req.Scope))
	if req.Scope == "" {
		req.Scope = ScopeAll
	}
	if _, ok := allowedScopes[req.Scope]; !ok {
		return fmt.Errorf("%w: unsupported scope %q", ErrInvalidInput, req.Scope)
	}
	req.TargetPackageIDs = normalizePackageIDs(req.TargetPackageIDs)
	if req.Scope == ScopeAll {
		req.TargetPackageIDs = []int64{}
	} else if len(req.TargetPackageIDs) == 0 {
		return fmt.Errorf("%w: target_package_ids required when scope is packages", ErrInvalidInput)
	}
	req.Category = strings.ToLower(strings.TrimSpace(req.Category))
	if req.Category == "" {
		req.Category = CategoryGeneral
	}
	if _, ok := allowedCategories[req.Category]; !ok {
		return fmt.Errorf("%w: unsupported category %q", ErrInvalidInput, req.Category)
	}
	req.PushTGChannelID = strings.TrimSpace(req.PushTGChannelID)
	return nil
}

func scanAnnouncement(scanner interface{ Scan(...any) error }) (Announcement, error) {
	var (
		a          Announcement
		targetJSON string
		pinned     int
		pushUsers  int
		pubRaw     string
		createdRaw string
		updatedRaw string
	)
	err := scanner.Scan(
		&a.ID, &a.Title, &a.Content, &a.Scope, &targetJSON, &a.Category,
		&pinned, &pushUsers, &a.PushTGChannelID, &a.TGPushedCount,
		&a.CreatedBy, &pubRaw, &createdRaw, &updatedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Announcement{}, ErrNotFound
	}
	if err != nil {
		return Announcement{}, err
	}
	a.TargetPackageIDs = parsePackageIDs(targetJSON)
	a.Pinned = pinned != 0
	a.PushTGBoundUsers = pushUsers != 0
	a.PublishedAt = parseDBTime(pubRaw)
	a.CreatedAt = parseDBTime(createdRaw)
	a.UpdatedAt = parseDBTime(updatedRaw)
	return a, nil
}

const announcementColumns = `
	id, title, content, scope, target_package_ids_json, category,
	pinned, push_tg_bound_users, push_tg_channel_id, tg_pushed_count,
	created_by, published_at, created_at, updated_at
`

// CreateAnnouncement stores a new announcement and pushes it via Telegram if enabled.
func (s *Service) CreateAnnouncement(ctx context.Context, req AnnouncementRequest, createdBy string) (Announcement, error) {
	if err := normalizeAnnouncementReq(&req); err != nil {
		return Announcement{}, err
	}
	targetJSON, _ := json.Marshal(req.TargetPackageIDs)
	nowStr := formatDBTime(s.now())

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO announcements (
			title, content, scope, target_package_ids_json, category,
			pinned, push_tg_bound_users, push_tg_channel_id, created_by,
			published_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		req.Title, req.Content, req.Scope, string(targetJSON), req.Category,
		boolInt(req.Pinned), boolInt(req.PushTGBoundUsers), req.PushTGChannelID,
		strings.TrimSpace(createdBy), nowStr, nowStr, nowStr,
	)
	if err != nil {
		return Announcement{}, err
	}
	id, _ := res.LastInsertId()
	ann, err := s.GetAnnouncement(ctx, id)
	if err != nil {
		return Announcement{}, err
	}

	if ann.PushTGBoundUsers || ann.PushTGChannelID != "" {
		pushed := s.pushAnnouncementTG(ctx, ann)
		if pushed > 0 {
			_, _ = s.db.ExecContext(ctx, `UPDATE announcements SET tg_pushed_count = ? WHERE id = ?`, pushed, ann.ID)
			ann.TGPushedCount = pushed
		}
	}
	return ann, nil
}

// GetAnnouncement retrieves an announcement by ID.
func (s *Service) GetAnnouncement(ctx context.Context, id int64) (Announcement, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+announcementColumns+` FROM announcements WHERE id = ?`, id)
	return scanAnnouncement(row)
}

// UpdateAnnouncement edits an existing announcement.
func (s *Service) UpdateAnnouncement(ctx context.Context, id int64, req AnnouncementRequest) (Announcement, error) {
	if err := normalizeAnnouncementReq(&req); err != nil {
		return Announcement{}, err
	}
	targetJSON, _ := json.Marshal(req.TargetPackageIDs)
	res, err := s.db.ExecContext(ctx, `
		UPDATE announcements SET
			title = ?, content = ?, scope = ?, target_package_ids_json = ?, category = ?,
			pinned = ?, push_tg_bound_users = ?, push_tg_channel_id = ?, updated_at = ?
		WHERE id = ?
	`,
		req.Title, req.Content, req.Scope, string(targetJSON), req.Category,
		boolInt(req.Pinned), boolInt(req.PushTGBoundUsers), req.PushTGChannelID,
		formatDBTime(s.now()), id,
	)
	if err != nil {
		return Announcement{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return Announcement{}, ErrNotFound
	}
	return s.GetAnnouncement(ctx, id)
}

// DeleteAnnouncement deletes an announcement by ID.
func (s *Service) DeleteAnnouncement(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM announcements WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ListAnnouncementsAdmin returns all announcements ordered by pinned desc, published_at desc.
func (s *Service) ListAnnouncementsAdmin(ctx context.Context, category string, limit int) ([]Announcement, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var args []any
	q := `SELECT ` + announcementColumns + ` FROM announcements`
	if cat := strings.TrimSpace(category); cat != "" {
		q += ` WHERE category = ?`
		args = append(args, cat)
	}
	q += ` ORDER BY pinned DESC, published_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Announcement, 0)
	for rows.Next() {
		a, err := scanAnnouncement(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListAnnouncementsForUser strictly enforces package-level visibility isolation:
// users ONLY see announcements with scope='all' or scope='packages' matching at least
// one package_id they currently hold in user_packages (status active/degraded).
func (s *Service) ListAnnouncementsForUser(ctx context.Context, username string, limit int) ([]Announcement, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	userPkgIDs := make(map[int64]struct{})
	if pkgs, err := s.listUserPackages(ctx, username); err == nil {
		for _, p := range pkgs {
			if p.Status == "active" || p.Status == "degraded" {
				userPkgIDs[p.PackageID] = struct{}{}
			}
		}
	}

	all, err := s.ListAnnouncementsAdmin(ctx, "", 500)
	if err != nil {
		return nil, err
	}
	visible := make([]Announcement, 0)
	for _, a := range all {
		if a.Scope == ScopeAll {
			visible = append(visible, a)
		} else if a.Scope == ScopePackages && intersectsPackageIDs(a.TargetPackageIDs, userPkgIDs) {
			visible = append(visible, a)
		}
		if len(visible) >= limit {
			break
		}
	}
	return visible, nil
}

func intersectsPackageIDs(targets []int64, owned map[int64]struct{}) bool {
	if len(owned) == 0 || len(targets) == 0 {
		return false
	}
	for _, id := range targets {
		if _, ok := owned[id]; ok {
			return true
		}
	}
	return false
}

// PublishGFWAnnouncement is the wiring entry point for M2 multi-source GFW block/recovery
// consensus callbacks. It persists a pinned/categorized announcement and broadcasts to TG.
func (s *Service) PublishGFWAnnouncement(ctx context.Context, event GFWEvent) (Announcement, error) {
	status := strings.ToLower(strings.TrimSpace(event.Status))
	category := CategoryGFWBlocked
	prefix := "🚨 节点被墙告警"
	pinned := true
	if status == "recovered" || status == "ok" || status == "gfw_recovered" {
		category = CategoryGFWRecovered
		prefix = "✅ 节点恢复连通"
		pinned = false
	}

	label := strings.TrimSpace(event.NodeName)
	if label == "" {
		label = redactHostPort(strings.TrimSpace(event.NodeKey))
	}
	if label == "" && event.Host != "" {
		label = maskIPString(event.Host)
	}
	if label == "" {
		label = "未知节点"
	}

	title := fmt.Sprintf("%s：%s", prefix, label)
	var content strings.Builder
	fmt.Fprintf(&content, "节点：%s\n", label)
	if len(event.Sources) > 0 {
		fmt.Fprintf(&content, "共识探测源：%s\n", strings.Join(event.Sources, ", "))
	}
	if len(event.AffectedServers) > 0 {
		fmt.Fprintf(&content, "涉及服务器：%s\n", strings.Join(event.AffectedServers, ", "))
	}
	if event.Detail != "" {
		detail := strings.TrimSpace(event.Detail)
		if host := strings.TrimSpace(event.Host); host != "" {
			masked := maskIPString(host)
			if event.Port > 0 {
				detail = strings.ReplaceAll(detail, fmt.Sprintf("%s:%d", host, event.Port), masked)
			}
			detail = strings.ReplaceAll(detail, host, masked)
		}
		fmt.Fprintf(&content, "详情：%s\n", detail)
	}

	cfg, _ := s.GetConfig(ctx)
	scope := ScopeAll
	targetIDs := normalizePackageIDs(event.AffectedPackageIDs)
	if len(targetIDs) > 0 {
		scope = ScopePackages
	}

	return s.CreateAnnouncement(ctx, AnnouncementRequest{
		Title:            title,
		Content:          strings.TrimSpace(content.String()),
		Scope:            scope,
		TargetPackageIDs: targetIDs,
		Category:         category,
		Pinned:           pinned,
		PushTGBoundUsers: true,
		PushTGChannelID:  cfg.BroadcastChatID,
	}, "system:probe-gfw")
}

func (s *Service) pushAnnouncementTG(ctx context.Context, ann Announcement) int {
	cfg, token, err := s.loadConfigWithToken(ctx)
	if err != nil || !cfg.BotEnabled || token == "" {
		return 0
	}
	badge := categoryBadgeText(ann.Category)
	text := fmt.Sprintf("%s <b>%s</b>\n\n%s", badge, html.EscapeString(ann.Title), html.EscapeString(ann.Content))

	sentTargets := make(map[string]struct{})
	pushed := 0

	if ch := strings.TrimSpace(ann.PushTGChannelID); ch != "" {
		if _, dup := sentTargets[ch]; !dup {
			if err := s.client.SendMessage(ctx, token, SendMessageRequest{
				ChatID:    ch,
				Text:      text,
				ParseMode: "HTML",
			}); err == nil {
				sentTargets[ch] = struct{}{}
				pushed++
			}
		}
	}

	if ann.PushTGBoundUsers {
		bindings, err := s.ListBindings(ctx)
		if err != nil {
			return pushed
		}
		targetSet := make(map[int64]struct{}, len(ann.TargetPackageIDs))
		for _, id := range ann.TargetPackageIDs {
			targetSet[id] = struct{}{}
		}
		for _, b := range bindings {
			key := fmt.Sprintf("%d", b.TGUserID)
			if _, dup := sentTargets[key]; dup {
				continue
			}
			if ann.Scope == ScopePackages {
				matched := false
				if pkgs, pErr := s.listUserPackages(ctx, b.Username); pErr == nil {
					for _, p := range pkgs {
						if p.Status != "active" && p.Status != "degraded" {
							continue
						}
						if _, ok := targetSet[p.PackageID]; ok {
							matched = true
							break
						}
					}
				}
				if !matched {
					continue
				}
			}
			if err := s.client.SendMessage(ctx, token, SendMessageRequest{
				ChatID:    b.TGUserID,
				Text:      text,
				ParseMode: "HTML",
			}); err == nil {
				sentTargets[key] = struct{}{}
				pushed++
			}
		}
	}
	return pushed
}

func redactHostPort(raw string) string {
	if raw == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		if net.ParseIP(host) != nil {
			return maskIPString(host)
		}
		return host
	}
	if net.ParseIP(raw) != nil {
		return maskIPString(raw)
	}
	return raw
}

func maskIPString(raw string) string {
	raw = strings.TrimSpace(strings.Trim(raw, "[]"))
	ip := net.ParseIP(raw)
	if ip == nil {
		return raw
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d.*.*", v4[0], v4[1])
	}
	parts := strings.Split(ip.String(), ":")
	if len(parts) >= 2 {
		return parts[0] + ":" + parts[1] + ":*:*"
	}
	return "***"
}

func categoryBadgeText(cat string) string {
	switch cat {
	case CategoryMaintenance:
		return "🛠 [维护]"
	case CategoryGFWBlocked:
		return "🚨 [被墙]"
	case CategoryGFWRecovered:
		return "✅ [恢复]"
	case CategoryPromo:
		return "🎁 [活动]"
	default:
		return "📢 [公告]"
	}
}
