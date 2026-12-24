package branding

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func openBrandTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "brand.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return db
}

func TestSanitizeCSSAndApplyBrandingXSS(t *testing.T) {
	malicious := `
		body { color: #d4af37; }
		</st/*comment*/yle><script>alert(1)</script>
		.x { background: expr/* */ession(alert(2)); -moz-binding: url(http://evil); }
		.y { background-image: url(\6a avascript:alert(3)); }
		@import url("https://evil.example/a.css");
	`
	clean := SanitizeCSS(malicious)
	low := strings.ToLower(clean)
	for _, bad := range []string{"</style", "<script", "expression(", "-moz-binding", "javascript:", "@import"} {
		if strings.Contains(low, bad) {
			t.Fatalf("SanitizeCSS failed to neutralize %q in %q", bad, clean)
		}
	}
	if !strings.Contains(clean, "#d4af37") {
		t.Fatalf("SanitizeCSS stripped legitimate CSS rule: %q", clean)
	}

	rawHTML := []byte(`<!doctype html><html><head><title>Old</title></head><body>ok</body></html>`)
	cfg := BrandConfig{
		SiteTitle:        `Subseek"><script>alert(1)</script>`,
		SiteDescription:  `" onfocus="alert(2)`,
		FaviconURL:       "javascript:alert(3)",
		LogoURL:          "https://cdn.example.com/logo.png",
		DefaultTheme:     ThemeBlackGold,
		WallpaperOpacity: 150, // clamped to 100
		GlassBlurPx:      -5,  // clamped to 0
		GlassSaturatePct: 180,
		CustomCSSEnabled: true,
	}
	rendered := string(ApplyBrandingToHTML(rawHTML, cfg))
	if strings.Contains(rendered, "<script>alert(1)</script>") || strings.Contains(rendered, "javascript:alert(3)") {
		t.Fatalf("ApplyBrandingToHTML leaked unescaped XSS payload: %s", rendered)
	}
	if !strings.Contains(rendered, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("expected escaped title in HTML: %s", rendered)
	}
	if !strings.Contains(rendered, `--subseek-wallpaper-opacity:100%`) || !strings.Contains(rendered, `--subseek-glass-blur:0px`) {
		t.Fatalf("expected clamped CSS vars in HTML: %s", rendered)
	}
	if !strings.Contains(rendered, `/api/public/custom.css`) {
		t.Fatalf("expected custom CSS link tag in HTML: %s", rendered)
	}
}

func TestBrandingRemoteCSSSSRFAndMultiProfileMerge(t *testing.T) {
	ctx := context.Background()
	db := openBrandTestDB(t)
	before := runtime.NumGoroutine()

	// Strict SSRF service (AllowLoopback=false).
	strictSvc, err := NewService(Deps{DB: db, AllowLoopback: false})
	if err != nil {
		t.Fatalf("NewService strict: %v", err)
	}
	defer strictSvc.Close()

	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("expected zero goroutines when auto_sync_enabled=false (before=%d after=%d)", before, after)
	}

	for _, target := range []string{"http://127.0.0.1:8080/a.css", "http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/x.css"} {
		p, err := strictSvc.CreateCSSProfile(ctx, UpsertCSSProfileRequest{
			Name:       "SSRF Test",
			SourceType: SourceTypeRemoteURL,
			RemoteURL:  target,
			Enabled:    true,
		})
		if err != nil {
			t.Fatalf("CreateCSSProfile(%s): %v", target, err)
		}
		if _, err := strictSvc.SyncRemoteCSSProfile(ctx, p.ID); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected ErrSSRFBlocked for %s, got %v", target, err)
		}
		_ = strictSvc.DeleteCSSProfile(ctx, p.ID)
	}

	// Loopback test server simulating a safe remote stylesheet with an injected tag.
	cssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write([]byte(`.remote { opacity: 0.9; } </style><script>bad()</script>`))
	}))
	defer cssSrv.Close()

	svc, err := NewService(Deps{DB: db, AllowLoopback: true})
	if err != nil {
		t.Fatalf("NewService loopback: %v", err)
	}
	defer svc.Close()

	p1, err := svc.CreateCSSProfile(ctx, UpsertCSSProfileRequest{
		Name:       "Second",
		SourceType: SourceTypeInline,
		InlineCSS:  `.second { color: gold; }`,
		Enabled:    true,
		SortOrder:  20,
	})
	if err != nil {
		t.Fatalf("Create p1: %v", err)
	}
	p2, err := svc.CreateCSSProfile(ctx, UpsertCSSProfileRequest{
		Name:       "Remote First",
		SourceType: SourceTypeRemoteURL,
		RemoteURL:  cssSrv.URL + "/theme.css",
		Enabled:    true,
		SortOrder:  10,
	})
	if err != nil {
		t.Fatalf("Create p2: %v", err)
	}
	if _, err := svc.CreateCSSProfile(ctx, UpsertCSSProfileRequest{
		Name:       "Disabled",
		SourceType: SourceTypeInline,
		InlineCSS:  `.hidden-profile { display: none; }`,
		Enabled:    false,
		SortOrder:  5,
	}); err != nil {
		t.Fatalf("Create disabled profile: %v", err)
	}

	synced, err := svc.SyncRemoteCSSProfile(ctx, p2.ID)
	if err != nil {
		t.Fatalf("SyncRemoteCSSProfile: %v", err)
	}
	if strings.Contains(strings.ToLower(synced.CachedCSS), "<script") {
		t.Fatalf("expected script stripped from cached CSS: %s", synced.CachedCSS)
	}

	merged, err := svc.BuildCombinedCSS(ctx)
	if err != nil {
		t.Fatalf("BuildCombinedCSS: %v", err)
	}
	idxRemote := strings.Index(merged, ".remote")
	idxSecond := strings.Index(merged, ".second")
	if idxRemote < 0 || idxSecond < 0 || idxRemote > idxSecond {
		t.Fatalf("expected sort_order respected (.remote before .second), got: %s", merged)
	}
	if strings.Contains(merged, ".hidden-profile") {
		t.Fatalf("disabled profile leaked into combined CSS: %s", merged)
	}
	_ = p1
}
