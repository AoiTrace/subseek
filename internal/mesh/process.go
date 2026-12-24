package mesh

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ProcessManager supervises an optional host headscale binary using strict whitelist arguments.
type ProcessManager struct {
	dataDir  string
	lookPath func(string) (string, error)

	mu        sync.Mutex
	cmd       *exec.Cmd
	cancel    context.CancelFunc
	done      chan struct{}
	pid       int
	lastError string
}

func newProcessManager(dataDir string, lookPath func(string) (string, error)) *ProcessManager {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return &ProcessManager{
		dataDir:  dataDir,
		lookPath: lookPath,
	}
}

// DetectBinary checks whether the configured headscale executable exists.
func (pm *ProcessManager) DetectBinary(configured string) (found bool, resolved string) {
	bin := strings.TrimSpace(configured)
	if bin == "" {
		bin = "headscale"
	}
	if !safeBinaryNameRe.MatchString(bin) {
		return false, ""
	}
	path, err := pm.lookPath(bin)
	if err != nil || path == "" {
		return false, ""
	}
	return true, path
}

// State reports whether the managed process is currently alive.
func (pm *ProcessManager) State() (running bool, pid int, lastError string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.cmd != nil && pm.done != nil {
		select {
		case <-pm.done:
			return false, 0, pm.lastError
		default:
			return true, pm.pid, pm.lastError
		}
	}
	return false, 0, pm.lastError
}

// Start writes a minimal headscale config YAML and launches `headscale serve --config <file>`.
func (pm *ProcessManager) Start(parent context.Context, cfg Config) error {
	found, binPath := pm.DetectBinary(cfg.HeadscaleBinaryPath)
	if !found {
		pm.mu.Lock()
		pm.lastError = ErrBinaryNotFound.Error()
		pm.mu.Unlock()
		return ErrBinaryNotFound
	}
	pm.mu.Lock()
	if pm.cmd != nil && pm.done != nil {
		select {
		case <-pm.done:
		default:
			pm.mu.Unlock()
			return nil
		}
	}
	pm.mu.Unlock()

	dir := pm.dataDir
	if strings.TrimSpace(dir) == "" {
		dir = filepath.Join(os.TempDir(), "subseek-mesh")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create mesh data dir: %w", err)
	}
	aclPath := filepath.Join(dir, "acl.json")
	if err := os.WriteFile(aclPath, []byte(cfg.ACLPolicyJSON), 0o600); err != nil {
		return fmt.Errorf("write mesh acl file: %w", err)
	}
	derpPath := filepath.Join(dir, "derp.json")
	derpBytes, _ := json.MarshalIndent(BuildDERPMap(cfg), "", "  ")
	if err := os.WriteFile(derpPath, derpBytes, 0o600); err != nil {
		return fmt.Errorf("write mesh derp file: %w", err)
	}
	cfgPath := filepath.Join(dir, "headscale.yaml")
	yamlContent := renderHeadscaleYAML(cfg, dir, aclPath, derpPath)
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		return fmt.Errorf("write headscale config: %w", err)
	}

	ctx, cancel := context.WithCancel(parent)
	// Strict whitelist arguments: no shell invocation, no arbitrary user flags.
	cmd := exec.CommandContext(ctx, binPath, "serve", "--config", cfgPath)
	if err := cmd.Start(); err != nil {
		cancel()
		pm.mu.Lock()
		pm.lastError = err.Error()
		pm.mu.Unlock()
		return fmt.Errorf("start headscale: %w", err)
	}
	done := make(chan struct{})
	pm.mu.Lock()
	pm.cmd = cmd
	pm.cancel = cancel
	pm.done = done
	pm.pid = cmd.Process.Pid
	pm.lastError = ""
	pm.mu.Unlock()

	go func() {
		err := cmd.Wait()
		pm.mu.Lock()
		if err != nil && ctx.Err() == nil {
			pm.lastError = err.Error()
		}
		pm.pid = 0
		pm.mu.Unlock()
		close(done)
	}()
	return nil
}

// Stop sends SIGTERM to headscale and waits up to 5s before killing it.
func (pm *ProcessManager) Stop() {
	pm.mu.Lock()
	cmd := pm.cmd
	cancel := pm.cancel
	done := pm.done
	pm.cmd = nil
	pm.cancel = nil
	pm.done = nil
	pm.pid = 0
	pm.mu.Unlock()

	if cmd == nil || done == nil {
		if cancel != nil {
			cancel()
		}
		return
	}
	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if cancel != nil {
			cancel()
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
	}
	if cancel != nil {
		cancel()
	}
}

func renderHeadscaleYAML(cfg Config, dataDir, aclPath, derpPath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "server_url: %q\n", cfg.ServerURL)
	fmt.Fprintf(&b, "listen_addr: %q\n", cfg.ListenAddr)
	fmt.Fprintf(&b, "metrics_listen_addr: %q\n", cfg.MetricsAddr)
	fmt.Fprintf(&b, "grpc_listen_addr: %q\n", cfg.GRPCListenAddr)
	fmt.Fprintf(&b, "noise:\n  private_key_path: %q\n", filepath.Join(dataDir, "noise_private.key"))
	fmt.Fprintf(&b, "prefixes:\n  v4: %q\n  v6: %q\n", cfg.IPPrefixV4, cfg.IPPrefixV6)
	fmt.Fprintf(&b, "database:\n  type: sqlite\n  sqlite:\n    path: %q\n", filepath.Join(dataDir, "headscale.db"))
	fmt.Fprintf(&b, "dns:\n  magic_dns: true\n  base_domain: %q\n", cfg.BaseDomain)
	fmt.Fprintf(&b, "policy:\n  mode: file\n  path: %q\n", aclPath)
	if cfg.DERPEnabled {
		fmt.Fprintf(&b, "derp:\n  server:\n    enabled: false\n  paths:\n    - %q\n  auto_update_enabled: false\n", derpPath)
	}
	return b.String()
}
