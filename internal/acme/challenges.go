package acme

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	validTokenRe    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	ErrInvalidToken = errors.New("invalid ACME HTTP-01 challenge token")
)

// HTTP01Solver exposes HTTP-01 challenge key authorizations during validation.
type HTTP01Solver interface {
	Present(ctx context.Context, token, keyAuth string) error
	CleanUp(ctx context.Context, token string) error
}

// WebrootSolver atomically writes HTTP-01 tokens inside <webroot>/.well-known/acme-challenge/.
type WebrootSolver struct {
	Webroot string
}

func (s *WebrootSolver) challengePath(token string) (string, error) {
	if !validTokenRe.MatchString(token) {
		return "", ErrInvalidToken
	}
	dir := filepath.Join(s.Webroot, ".well-known", "acme-challenge")
	target := filepath.Join(dir, token)
	rel, err := filepath.Rel(dir, target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", ErrInvalidToken
	}
	return target, nil
}

func (s *WebrootSolver) Present(_ context.Context, token, keyAuth string) error {
	target, err := s.challengePath(token)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, []byte(keyAuth), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func (s *WebrootSolver) CleanUp(_ context.Context, token string) error {
	target, err := s.challengePath(token)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// StandaloneSolver runs a temporary HTTP server to answer /.well-known/acme-challenge/<token>.
type StandaloneSolver struct {
	BindAddr string
	mu       sync.Mutex
	tokens   map[string]string
	srv      *http.Server
	ln       net.Listener
	Addr     string
}

func NewStandaloneSolver(bindAddr string) *StandaloneSolver {
	if bindAddr == "" {
		bindAddr = ":80"
	}
	return &StandaloneSolver{
		BindAddr: bindAddr,
		tokens:   make(map[string]string),
	}
}

func (s *StandaloneSolver) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.BindAddr)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/acme-challenge/", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.URL.Path, "/.well-known/acme-challenge/")
		if !validTokenRe.MatchString(tok) {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		val, ok := s.tokens[tok]
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(val))
	})
	s.ln = ln
	s.Addr = ln.Addr().String()
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		_ = s.srv.Serve(ln)
	}()
	return nil
}

func (s *StandaloneSolver) Stop(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.ln = nil
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (s *StandaloneSolver) Present(_ context.Context, token, keyAuth string) error {
	if !validTokenRe.MatchString(token) {
		return ErrInvalidToken
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("start standalone http-01 listener: %w", err)
	}
	s.mu.Lock()
	s.tokens[token] = keyAuth
	s.mu.Unlock()
	return nil
}

func (s *StandaloneSolver) CleanUp(_ context.Context, token string) error {
	s.mu.Lock()
	delete(s.tokens, token)
	empty := len(s.tokens) == 0
	s.mu.Unlock()
	if empty {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Stop(ctx)
	}
	return nil
}
