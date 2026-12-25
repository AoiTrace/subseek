package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AoiTrace/subseek/internal/version"
)

func TestUpdateCheckIncludesCurrentVersionOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}))
	defer srv.Close()

	origURL := githubAPIURL
	githubAPIURL = srv.URL + "/repos/%s/releases/latest"
	t.Cleanup(func() { githubAPIURL = origURL })

	rec := httptest.NewRecorder()
	NewUpdateCheckHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/update/check", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON: %v body=%s", err, rec.Body.String())
	}
	if got := payload["current_version"]; got != version.Version {
		t.Fatalf("current_version=%v, want %q (body=%s)", got, version.Version, rec.Body.String())
	}
	errMsg, _ := payload["error"].(string)
	if !strings.Contains(errMsg, "检查更新失败") {
		t.Fatalf("error=%q does not contain 检查更新失败", errMsg)
	}
}

func TestUpdateCheckIncludesCurrentVersionOnSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(GitHubRelease{
			TagName: "v0.2.0",
			HTMLURL: "https://example.invalid/release/v0.2.0",
			Body:    "release notes",
		})
	}))
	defer srv.Close()

	origURL := githubAPIURL
	githubAPIURL = srv.URL + "/repos/%s/releases/latest"
	t.Cleanup(func() { githubAPIURL = origURL })

	rec := httptest.NewRecorder()
	NewUpdateCheckHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/update/check", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var info UpdateInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("invalid JSON: %v body=%s", err, rec.Body.String())
	}
	if info.CurrentVersion != version.Version {
		t.Fatalf("current_version=%q, want %q", info.CurrentVersion, version.Version)
	}
	if info.LatestVersion != "0.2.0" || !info.HasUpdate {
		t.Fatalf("unexpected update info: %+v", info)
	}
}

func TestUpdateCheckMethodNotAllowedIncludesCurrentVersion(t *testing.T) {
	rec := httptest.NewRecorder()
	NewUpdateCheckHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/update/check", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON: %v body=%s", err, rec.Body.String())
	}
	if got := payload["current_version"]; got != version.Version {
		t.Fatalf("current_version=%v, want %q", got, version.Version)
	}
}
