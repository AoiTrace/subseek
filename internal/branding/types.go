package branding

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"
)

const (
	MaxCSSBytes          = 256 * 1024 // 256 KiB cap for remote or inline CSS
	MaxRemoteRedirects   = 3
	RemoteFetchTimeout   = 10 * time.Second
	DefaultSyncInterval  = 60 // minutes
	MinSyncIntervalMin   = 5
	ThemeGlass           = "glass"
	ThemeBlackGold       = "blackgold"
	ThemeFlat            = "flat"
	ThemeAnime           = "anime"
	SourceTypeInline     = "inline"
	SourceTypeRemoteURL  = "remote_url"
)

var (
	validThemes = map[string]bool{
		ThemeGlass:     true,
		ThemeBlackGold: true,
		ThemeFlat:      true,
		ThemeAnime:     true,
	}

	ErrInvalidTheme      = errors.New("invalid default_theme (must be glass, blackgold, flat, or anime)")
	ErrInvalidAssetURL   = errors.New("invalid or unsafe URL")
	ErrInvalidSourceType = errors.New("source_type must be inline or remote_url")
	ErrSSRFBlocked       = errors.New("remote CSS URL resolves to a blocked private, loopback, or reserved IP")
	ErrCSSFetchFailed    = errors.New("failed to fetch remote CSS")
	ErrCSSContentType    = errors.New("remote CSS response Content-Type must be text/css or text/plain")
	ErrCSSTooLarge       = errors.New("CSS exceeds 256KB limit")
	ErrNotFound          = errors.New("branding CSS profile not found")
)

// Deps supplies narrow dependencies for branding Service.
type Deps struct {
	DB            *sql.DB
	Now           func() time.Time
	AllowLoopback bool // Test-only toggle to permit loopback remote CSS servers.
	Resolver      func(ctx context.Context, host string) ([]net.IPAddr, error)
	HTTPClient    *http.Client
}

// BrandConfig represents runtime panel branding, theme, and glass parameters.
type BrandConfig struct {
	SiteTitle          string    `json:"site_title"`
	SiteSubtitle       string    `json:"site_subtitle"`
	SiteDescription    string    `json:"site_description"`
	LogoURL            string    `json:"logo_url"`
	FaviconURL         string    `json:"favicon_url"`
	FooterText         string    `json:"footer_text"`
	DefaultTheme       string    `json:"default_theme"`
	WallpaperOpacity   int       `json:"wallpaper_opacity"`   // 0..100
	GlassBlurPx        int       `json:"glass_blur_px"`       // 0..40
	GlassSaturatePct   int       `json:"glass_saturate_pct"`  // 100..250
	CustomCSSEnabled   bool      `json:"custom_css_enabled"`
	AutoSyncEnabled    bool      `json:"auto_sync_enabled"`
	AutoSyncIntervalMin int      `json:"auto_sync_interval_min"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// UpdateBrandConfigRequest updates branding configuration fields.
type UpdateBrandConfigRequest struct {
	SiteTitle           *string `json:"site_title,omitempty"`
	SiteSubtitle        *string `json:"site_subtitle,omitempty"`
	SiteDescription     *string `json:"site_description,omitempty"`
	LogoURL             *string `json:"logo_url,omitempty"`
	FaviconURL          *string `json:"favicon_url,omitempty"`
	FooterText          *string `json:"footer_text,omitempty"`
	DefaultTheme        *string `json:"default_theme,omitempty"`
	WallpaperOpacity    *int    `json:"wallpaper_opacity,omitempty"`
	GlassBlurPx         *int    `json:"glass_blur_px,omitempty"`
	GlassSaturatePct    *int    `json:"glass_saturate_pct,omitempty"`
	CustomCSSEnabled    *bool   `json:"custom_css_enabled,omitempty"`
	AutoSyncEnabled     *bool   `json:"auto_sync_enabled,omitempty"`
	AutoSyncIntervalMin *int    `json:"auto_sync_interval_min,omitempty"`
}

// CSSProfile represents a single inline or remote_url custom CSS layer.
type CSSProfile struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	SourceType   string     `json:"source_type"`
	InlineCSS    string     `json:"inline_css"`
	RemoteURL    string     `json:"remote_url"`
	CachedCSS    string     `json:"cached_css"`
	Enabled      bool       `json:"enabled"`
	SortOrder    int        `json:"sort_order"`
	LastSyncedAt *time.Time `json:"last_synced_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// UpsertCSSProfileRequest creates or updates a custom CSS profile.
type UpsertCSSProfileRequest struct {
	Name       string `json:"name"`
	SourceType string `json:"source_type"`
	InlineCSS  string `json:"inline_css"`
	RemoteURL  string `json:"remote_url"`
	Enabled    bool   `json:"enabled"`
	SortOrder  int    `json:"sort_order"`
}

func safeTheme(theme string) string {
	if validThemes[theme] {
		return theme
	}
	return ThemeGlass
}

func clampInt(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}
