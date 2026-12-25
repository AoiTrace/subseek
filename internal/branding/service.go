package branding

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Service manages runtime branding settings, glass parameters, and multi-profile CSS sync.
// Starts zero background goroutines unless auto_sync_enabled is true AND remote_url profiles exist.
type Service struct {
	deps    Deps
	db      *sql.DB
	nowFn   func() time.Time
	fetcher *cssFetcher

	syncMu     sync.Mutex
	syncCancel context.CancelFunc
	syncWG     sync.WaitGroup
	onChanged  func(BrandConfig)
	closed     bool
}

// SetOnChanged registers a callback invoked whenever branding config or CSS profiles change.
func (s *Service) SetOnChanged(fn func(BrandConfig)) {
	s.syncMu.Lock()
	s.onChanged = fn
	s.syncMu.Unlock()
}

func (s *Service) notifyChanged(ctx context.Context) {
	s.syncMu.Lock()
	fn := s.onChanged
	s.syncMu.Unlock()
	if fn == nil {
		return
	}
	if cfg, err := s.GetConfig(ctx); err == nil {
		fn(cfg)
	}
}

// NewService constructs a branding Service with zero background goroutines at rest.
func NewService(deps Deps) (*Service, error) {
	if deps.DB == nil {
		return nil, errors.New("branding.NewService: nil db")
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	fetcher := newCSSFetcher(deps.AllowLoopback, deps.HTTPClient)
	if deps.Resolver != nil {
		fetcher.resolver = deps.Resolver
	}
	return &Service{
		deps:    deps,
		db:      deps.DB,
		nowFn:   nowFn,
		fetcher: fetcher,
	}, nil
}

// GetConfig returns the current singleton BrandConfig.
func (s *Service) GetConfig(ctx context.Context) (BrandConfig, error) {
	var (
		cfg       BrandConfig
		cssEn     int
		autoSync  int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT site_title, site_subtitle, site_description, logo_url, favicon_url, footer_text,
		       default_theme, wallpaper_opacity, glass_blur_px, glass_saturate_pct,
		       custom_css_enabled, auto_sync_enabled, auto_sync_interval_min, updated_at
		FROM branding_config WHERE id = 1`).
		Scan(&cfg.SiteTitle, &cfg.SiteSubtitle, &cfg.SiteDescription, &cfg.LogoURL,
			&cfg.FaviconURL, &cfg.FooterText, &cfg.DefaultTheme, &cfg.WallpaperOpacity,
			&cfg.GlassBlurPx, &cfg.GlassSaturatePct, &cssEn, &autoSync,
			&cfg.AutoSyncIntervalMin, &cfg.UpdatedAt)
	if err != nil {
		return BrandConfig{}, err
	}
	cfg.DefaultTheme = safeTheme(cfg.DefaultTheme)
	cfg.WallpaperOpacity = clampInt(cfg.WallpaperOpacity, 0, 100)
	cfg.GlassBlurPx = clampInt(cfg.GlassBlurPx, 0, 40)
	cfg.GlassSaturatePct = clampInt(cfg.GlassSaturatePct, 100, 250)
	cfg.CustomCSSEnabled = cssEn != 0
	cfg.AutoSyncEnabled = autoSync != 0
	if cfg.AutoSyncIntervalMin < MinSyncIntervalMin {
		cfg.AutoSyncIntervalMin = DefaultSyncInterval
	}
	return cfg, nil
}

// UpdateConfig validates and updates branding settings, adjusting auto-sync lifecycle cleanly.
func (s *Service) UpdateConfig(ctx context.Context, req UpdateBrandConfigRequest) (BrandConfig, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return BrandConfig{}, err
	}
	if req.SiteTitle != nil {
		cfg.SiteTitle = strings.TrimSpace(*req.SiteTitle)
	}
	if cfg.SiteTitle == "" {
		cfg.SiteTitle = "Subseek"
	}
	if req.SiteSubtitle != nil {
		cfg.SiteSubtitle = strings.TrimSpace(*req.SiteSubtitle)
	}
	if req.SiteDescription != nil {
		cfg.SiteDescription = strings.TrimSpace(*req.SiteDescription)
	}
	if req.LogoURL != nil {
		u, err := ValidateSafeAssetURL(*req.LogoURL)
		if err != nil {
			return BrandConfig{}, err
		}
		cfg.LogoURL = u
	}
	if req.FaviconURL != nil {
		u, err := ValidateSafeAssetURL(*req.FaviconURL)
		if err != nil {
			return BrandConfig{}, err
		}
		cfg.FaviconURL = u
	}
	if req.FooterText != nil {
		cfg.FooterText = strings.TrimSpace(*req.FooterText)
	}
	if req.DefaultTheme != nil {
		t := strings.ToLower(strings.TrimSpace(*req.DefaultTheme))
		if !validThemes[t] {
			return BrandConfig{}, ErrInvalidTheme
		}
		cfg.DefaultTheme = t
	}
	if req.WallpaperOpacity != nil {
		cfg.WallpaperOpacity = clampInt(*req.WallpaperOpacity, 0, 100)
	}
	if req.GlassBlurPx != nil {
		cfg.GlassBlurPx = clampInt(*req.GlassBlurPx, 0, 40)
	}
	if req.GlassSaturatePct != nil {
		cfg.GlassSaturatePct = clampInt(*req.GlassSaturatePct, 100, 250)
	}
	if req.CustomCSSEnabled != nil {
		cfg.CustomCSSEnabled = *req.CustomCSSEnabled
	}
	if req.AutoSyncEnabled != nil {
		cfg.AutoSyncEnabled = *req.AutoSyncEnabled
	}
	if req.AutoSyncIntervalMin != nil {
		cfg.AutoSyncIntervalMin = max(MinSyncIntervalMin, *req.AutoSyncIntervalMin)
	}

	if _, err := s.db.ExecContext(ctx, `
		UPDATE branding_config SET
			site_title = ?, site_subtitle = ?, site_description = ?, logo_url = ?, favicon_url = ?,
			footer_text = ?, default_theme = ?, wallpaper_opacity = ?, glass_blur_px = ?,
			glass_saturate_pct = ?, custom_css_enabled = ?, auto_sync_enabled = ?,
			auto_sync_interval_min = ?, updated_at = ?
		WHERE id = 1`,
		cfg.SiteTitle, cfg.SiteSubtitle, cfg.SiteDescription, cfg.LogoURL, cfg.FaviconURL,
		cfg.FooterText, cfg.DefaultTheme, cfg.WallpaperOpacity, cfg.GlassBlurPx,
		cfg.GlassSaturatePct, boolToInt(cfg.CustomCSSEnabled), boolToInt(cfg.AutoSyncEnabled),
		cfg.AutoSyncIntervalMin, s.nowFn().UTC()); err != nil {
		return BrandConfig{}, err
	}
	_ = s.StartAutoSyncIfNeeded(context.Background())
	updated, err := s.GetConfig(ctx)
	if err == nil {
		s.notifyChanged(ctx)
	}
	return updated, err
}

// ListCSSProfiles lists all custom CSS profiles ordered by sort_order ASC, id ASC.
func (s *Service) ListCSSProfiles(ctx context.Context) ([]CSSProfile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, source_type, inline_css, remote_url, cached_css, enabled,
		       sort_order, last_synced_at, last_error, created_at, updated_at
		FROM branding_css_profiles
		ORDER BY sort_order ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CSSProfile, 0)
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetCSSProfile loads a single CSS profile.
func (s *Service) GetCSSProfile(ctx context.Context, id int64) (*CSSProfile, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, source_type, inline_css, remote_url, cached_css, enabled,
		       sort_order, last_synced_at, last_error, created_at, updated_at
		FROM branding_css_profiles WHERE id = ?`, id)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// CreateCSSProfile adds a new inline or remote_url CSS profile (inline CSS is sanitized immediately).
func (s *Service) CreateCSSProfile(ctx context.Context, req UpsertCSSProfileRequest) (*CSSProfile, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("profile name is required")
	}
	sourceType := strings.ToLower(strings.TrimSpace(req.SourceType))
	if sourceType == "" {
		sourceType = SourceTypeInline
	}
	if sourceType != SourceTypeInline && sourceType != SourceTypeRemoteURL {
		return nil, ErrInvalidSourceType
	}
	var inlineCSS, remoteURL string
	if sourceType == SourceTypeInline {
		if len(req.InlineCSS) > MaxCSSBytes {
			return nil, ErrCSSTooLarge
		}
		inlineCSS = SanitizeCSS(req.InlineCSS)
	} else {
		u, err := ValidateSafeAssetURL(req.RemoteURL)
		if err != nil || !strings.HasPrefix(strings.ToLower(u), "http") {
			return nil, ErrInvalidAssetURL
		}
		remoteURL = u
	}
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO branding_css_profiles (
			name, source_type, inline_css, remote_url, cached_css, enabled, sort_order, created_at, updated_at
		) VALUES (?, ?, ?, ?, '', ?, ?, ?, ?)`,
		name, sourceType, inlineCSS, remoteURL, boolToInt(req.Enabled), req.SortOrder, now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	_ = s.StartAutoSyncIfNeeded(context.Background())
	s.notifyChanged(ctx)
	return s.GetCSSProfile(ctx, id)
}

// UpdateCSSProfile updates an existing CSS profile.
func (s *Service) UpdateCSSProfile(ctx context.Context, id int64, req UpsertCSSProfileRequest) (*CSSProfile, error) {
	cur, err := s.GetCSSProfile(ctx, id)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = cur.Name
	}
	sourceType := strings.ToLower(strings.TrimSpace(req.SourceType))
	if sourceType == "" {
		sourceType = cur.SourceType
	}
	if sourceType != SourceTypeInline && sourceType != SourceTypeRemoteURL {
		return nil, ErrInvalidSourceType
	}
	var inlineCSS, remoteURL string
	if sourceType == SourceTypeInline {
		if len(req.InlineCSS) > MaxCSSBytes {
			return nil, ErrCSSTooLarge
		}
		inlineCSS = SanitizeCSS(req.InlineCSS)
	} else {
		u, err := ValidateSafeAssetURL(req.RemoteURL)
		if err != nil || !strings.HasPrefix(strings.ToLower(u), "http") {
			return nil, ErrInvalidAssetURL
		}
		remoteURL = u
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE branding_css_profiles
		SET name = ?, source_type = ?, inline_css = ?, remote_url = ?, enabled = ?, sort_order = ?, updated_at = ?
		WHERE id = ?`,
		name, sourceType, inlineCSS, remoteURL, boolToInt(req.Enabled), req.SortOrder, s.nowFn().UTC(), id); err != nil {
		return nil, err
	}
	_ = s.StartAutoSyncIfNeeded(context.Background())
	s.notifyChanged(ctx)
	return s.GetCSSProfile(ctx, id)
}

// DeleteCSSProfile deletes a CSS profile and stops auto-sync if no remote profiles remain.
func (s *Service) DeleteCSSProfile(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM branding_css_profiles WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_ = s.StartAutoSyncIfNeeded(context.Background())
	s.notifyChanged(ctx)
	return nil
}

// SyncRemoteCSSProfile performs an SSRF-safe HTTP fetch, sanitizes the returned CSS, and caches it.
func (s *Service) SyncRemoteCSSProfile(ctx context.Context, id int64) (*CSSProfile, error) {
	p, err := s.GetCSSProfile(ctx, id)
	if err != nil {
		return nil, err
	}
	if p.SourceType != SourceTypeRemoteURL {
		return p, nil
	}
	now := s.nowFn().UTC()
	css, fetchErr := s.fetcher.Fetch(ctx, p.RemoteURL)
	if fetchErr != nil {
		_, _ = s.db.ExecContext(ctx, `UPDATE branding_css_profiles SET last_error = ?, updated_at = ? WHERE id = ?`,
			fetchErr.Error(), now, id)
		return nil, fetchErr
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE branding_css_profiles
		SET cached_css = ?, last_synced_at = ?, last_error = '', updated_at = ?
		WHERE id = ?`, css, now, now, id); err != nil {
		return nil, err
	}
	return s.GetCSSProfile(ctx, id)
}

// BuildCombinedCSS concatenates all enabled CSS profiles in sort_order ASC, id ASC after sanitization.
func (s *Service) BuildCombinedCSS(ctx context.Context) (string, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return "", err
	}
	if !cfg.CustomCSSEnabled {
		return "", nil
	}
	profiles, err := s.ListCSSProfiles(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range profiles {
		if !p.Enabled {
			continue
		}
		var body string
		if p.SourceType == SourceTypeRemoteURL {
			body = SanitizeCSS(p.CachedCSS)
		} else {
			body = SanitizeCSS(p.InlineCSS)
		}
		if body == "" {
			continue
		}
		fmt.Fprintf(&b, "/* profile:%d */\n%s\n\n", p.ID, body)
	}
	return b.String(), nil
}

// StartAutoSyncIfNeeded runs a single cancellable background loop ONLY when auto_sync_enabled=true
// AND at least one enabled remote_url CSS profile exists.
func (s *Service) StartAutoSyncIfNeeded(parent context.Context) error {
	s.syncMu.Lock()
	if s.closed {
		s.syncMu.Unlock()
		return nil
	}
	qCtx := context.WithoutCancel(parent)
	cfg, err := s.GetConfig(qCtx)
	if err != nil {
		s.syncMu.Unlock()
		return err
	}
	var remoteCount int
	if err := s.db.QueryRowContext(qCtx, `SELECT COUNT(1) FROM branding_css_profiles WHERE enabled = 1 AND source_type = 'remote_url'`).Scan(&remoteCount); err != nil {
		s.syncMu.Unlock()
		return err
	}
	if !cfg.AutoSyncEnabled || remoteCount == 0 {
		cancel := s.syncCancel
		s.syncCancel = nil
		s.syncMu.Unlock()
		if cancel != nil {
			cancel()
			s.syncWG.Wait()
		}
		return nil
	}
	if s.syncCancel != nil {
		s.syncMu.Unlock()
		return nil
	}
	interval := time.Duration(max(MinSyncIntervalMin, cfg.AutoSyncIntervalMin)) * time.Minute
	ctx, cancel := context.WithCancel(parent)
	s.syncCancel = cancel
	s.syncWG.Add(1)
	s.syncMu.Unlock()

	go s.runAutoSync(ctx, interval)
	return nil
}

func (s *Service) runAutoSync(ctx context.Context, interval time.Duration) {
	defer s.syncWG.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			profiles, err := s.ListCSSProfiles(ctx)
			if err != nil {
				continue
			}
			for _, p := range profiles {
				if p.Enabled && p.SourceType == SourceTypeRemoteURL {
					_, _ = s.SyncRemoteCSSProfile(ctx, p.ID)
				}
			}
		}
	}
}

// Close cancels any active remote CSS auto-sync loop and waits for exit.
func (s *Service) Close() {
	s.syncMu.Lock()
	s.closed = true
	cancel := s.syncCancel
	s.syncCancel = nil
	s.syncMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.syncWG.Wait()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProfile(r rowScanner) (CSSProfile, error) {
	var (
		p          CSSProfile
		en         int
		lastSynced sql.NullTime
	)
	if err := r.Scan(&p.ID, &p.Name, &p.SourceType, &p.InlineCSS, &p.RemoteURL, &p.CachedCSS,
		&en, &p.SortOrder, &lastSynced, &p.LastError, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return CSSProfile{}, err
	}
	p.Enabled = en != 0
	if lastSynced.Valid {
		t := lastSynced.Time
		p.LastSyncedAt = &t
	}
	return p, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
