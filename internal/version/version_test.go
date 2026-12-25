package version

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestVersionMatchesFrontendAndSemver(t *testing.T) {
	if Version != "0.1.0" {
		t.Fatalf("expected Version 0.1.0, got %q", Version)
	}
	semverRe := regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)
	if !semverRe.MatchString(Version) {
		t.Fatalf("Version %q is not valid semver", Version)
	}

	root := filepath.Join("..", "..")

	pkgBytes, err := os.ReadFile(filepath.Join(root, "frontend", "package.json"))
	if err != nil {
		t.Fatalf("read frontend/package.json: %v", err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(pkgBytes, &pkg); err != nil {
		t.Fatalf("parse frontend/package.json: %v", err)
	}
	if pkg.Version != Version {
		t.Fatalf("version mismatch: internal/version/version.go=%q frontend/package.json=%q", Version, pkg.Version)
	}

	hookBytes, err := os.ReadFile(filepath.Join(root, "frontend", "src", "hooks", "use-version-check.ts"))
	if err != nil {
		t.Fatalf("read use-version-check.ts: %v", err)
	}
	hookRe := regexp.MustCompile(`const CURRENT_VERSION = '([^']+)'`)
	m := hookRe.FindStringSubmatch(string(hookBytes))
	if len(m) != 2 {
		t.Fatalf("CURRENT_VERSION constant not found in use-version-check.ts")
	}
	if strings.TrimSpace(m[1]) != Version {
		t.Fatalf("version mismatch: internal/version/version.go=%q use-version-check.ts=%q", Version, m[1])
	}
}
