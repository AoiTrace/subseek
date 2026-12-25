package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadEmbeddedIndexFallsBackWithoutPanicWhenIndexMissing(t *testing.T) {
	emptyDist := fstest.MapFS{
		".gitkeep": {Data: []byte{}},
	}

	got := string(loadEmbeddedIndex(emptyDist))
	for _, placeholder := range []string{
		panelWallpaperPlaceholder,
		glassTonePlaceholder,
		reduceTransparencyPlaceholder,
		pwaEnabledPlaceholder,
	} {
		if !strings.Contains(got, placeholder) {
			t.Fatalf("fallback index HTML missing placeholder %q:\n%s", placeholder, got)
		}
	}
}

func TestLoadEmbeddedIndexPrefersRealIndexWhenPresent(t *testing.T) {
	want := "<!doctype html><html><body>real build</body></html>"
	distWithIndex := fstest.MapFS{
		"index.html": {Data: []byte(want)},
	}

	got := string(loadEmbeddedIndex(distWithIndex))
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFallbackIndexReplacesAllPlaceholdersAndServesHTTP200(t *testing.T) {
	initOnce.Do(initialize)
	apprMu.Lock()
	savedIndex := indexBytes
	savedWall := currentWallpaperCSS
	savedTone := currentGlassTone
	savedReduce := currentReduce
	savedPWA := currentPWAEnabled
	indexBytes = loadEmbeddedIndex(fstest.MapFS{".gitkeep": {Data: []byte{}}})
	currentWallpaperCSS = ":root { --g-dim: 0.4; }"
	currentGlassTone = "sea"
	currentReduce = true
	currentPWAEnabled = false
	rebuildServedIndexLocked()
	apprMu.Unlock()
	t.Cleanup(func() {
		apprMu.Lock()
		indexBytes = savedIndex
		currentWallpaperCSS = savedWall
		currentGlassTone = savedTone
		currentReduce = savedReduce
		currentPWAEnabled = savedPWA
		rebuildServedIndexLocked()
		apprMu.Unlock()
	})

	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, leaked := range []string{
		panelWallpaperPlaceholder,
		glassTonePlaceholder,
		reduceTransparencyPlaceholder,
		pwaEnabledPlaceholder,
	} {
		if strings.Contains(body, leaked) {
			t.Fatalf("placeholder %q was not replaced:\n%s", leaked, body)
		}
	}
	if !strings.Contains(body, `content="false"`) || !strings.Contains(body, `--g-dim: 0.4;`) || !strings.Contains(body, `'sea'`) || !strings.Contains(body, `'true'`) {
		t.Fatalf("injected values missing from fallback response:\n%s", body)
	}
}
