package xraywizard

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
)

var ErrRealityDomainNotFound = errors.New("reality domain not found")

// RealityDomainRecord maps to the reality_domains table.
type RealityDomainRecord struct {
	ID            int64      `json:"id"`
	Domain        string     `json:"domain"`
	RegionHint    string     `json:"region_hint"`
	Category      string     `json:"category"`
	LastLatencyMs int64      `json:"last_latency_ms"`
	LastTLSOK     bool       `json:"last_tls_ok"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	CheckedBySrv  *int64     `json:"checked_by_srv"`
	Enabled       bool       `json:"enabled"`
	CreatedAt     time.Time  `json:"created_at"`
}

// RealityDomainStore abstracts persistence for the shared Reality domain pool.
type RealityDomainStore interface {
	ListRealityDomains(ctx context.Context) ([]RealityDomainRecord, error)
	GetRealityDomain(ctx context.Context, id int64) (*RealityDomainRecord, error)
	CreateRealityDomain(ctx context.Context, rec *RealityDomainRecord) error
	UpdateRealityDomain(ctx context.Context, rec *RealityDomainRecord) error
	DeleteRealityDomain(ctx context.Context, id int64) error
	UpdateProbeResult(ctx context.Context, domain string, latencyMs int64, tlsOK bool, checkedBy *int64, checkedAt time.Time) error
}

// SQLRealityDomainStore implements RealityDomainStore against the reality_domains table.
type SQLRealityDomainStore struct {
	db *sql.DB
}

func NewSQLRealityDomainStore(db *sql.DB) *SQLRealityDomainStore {
	return &SQLRealityDomainStore{db: db}
}

func scanRealityDomain(row interface{ Scan(...any) error }) (*RealityDomainRecord, error) {
	var r RealityDomainRecord
	var tlsOK, enabled int
	var lastChecked sql.NullTime
	var checkedBy sql.NullInt64
	if err := row.Scan(&r.ID, &r.Domain, &r.RegionHint, &r.Category, &r.LastLatencyMs, &tlsOK, &lastChecked, &checkedBy, &enabled, &r.CreatedAt); err != nil {
		return nil, err
	}
	r.LastTLSOK = tlsOK == 1
	r.Enabled = enabled == 1
	if lastChecked.Valid {
		t := lastChecked.Time
		r.LastCheckedAt = &t
	}
	if checkedBy.Valid {
		v := checkedBy.Int64
		r.CheckedBySrv = &v
	}
	return &r, nil
}

func (s *SQLRealityDomainStore) ListRealityDomains(ctx context.Context) ([]RealityDomainRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, domain, region_hint, category, last_latency_ms, last_tls_ok, last_checked_at, checked_by_srv, enabled, created_at FROM reality_domains ORDER BY last_tls_ok DESC, CASE WHEN last_latency_ms < 0 THEN 999999 ELSE last_latency_ms END ASC, domain ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RealityDomainRecord, 0)
	for rows.Next() {
		r, err := scanRealityDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *SQLRealityDomainStore) GetRealityDomain(ctx context.Context, id int64) (*RealityDomainRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, domain, region_hint, category, last_latency_ms, last_tls_ok, last_checked_at, checked_by_srv, enabled, created_at FROM reality_domains WHERE id = ?`, id)
	r, err := scanRealityDomain(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRealityDomainNotFound
	}
	return r, err
}

func (s *SQLRealityDomainStore) CreateRealityDomain(ctx context.Context, rec *RealityDomainRecord) error {
	now := time.Now().UTC()
	if rec.Category == "" {
		rec.Category = "general"
	}
	enabled := 0
	if rec.Enabled {
		enabled = 1
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO reality_domains (domain, region_hint, category, last_latency_ms, last_tls_ok, enabled, created_at) VALUES (?, ?, ?, -1, 0, ?, ?)`,
		strings.ToLower(strings.TrimSpace(rec.Domain)), rec.RegionHint, rec.Category, enabled, now,
	)
	if err != nil {
		return err
	}
	rec.ID, _ = res.LastInsertId()
	rec.Domain = strings.ToLower(strings.TrimSpace(rec.Domain))
	rec.LastLatencyMs = -1
	rec.CreatedAt = now
	return nil
}

func (s *SQLRealityDomainStore) UpdateRealityDomain(ctx context.Context, rec *RealityDomainRecord) error {
	enabled := 0
	if rec.Enabled {
		enabled = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE reality_domains SET domain = ?, region_hint = ?, category = ?, enabled = ? WHERE id = ?`,
		strings.ToLower(strings.TrimSpace(rec.Domain)), rec.RegionHint, rec.Category, enabled, rec.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrRealityDomainNotFound
	}
	return nil
}

func (s *SQLRealityDomainStore) DeleteRealityDomain(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM reality_domains WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrRealityDomainNotFound
	}
	return nil
}

func (s *SQLRealityDomainStore) UpdateProbeResult(ctx context.Context, domain string, latencyMs int64, tlsOK bool, checkedBy *int64, checkedAt time.Time) error {
	okInt := 0
	if tlsOK {
		okInt = 1
	}
	var srv sql.NullInt64
	if checkedBy != nil {
		srv = sql.NullInt64{Int64: *checkedBy, Valid: true}
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE reality_domains SET last_latency_ms = ?, last_tls_ok = ?, last_checked_at = ?, checked_by_srv = ? WHERE domain = ?`,
		latencyMs, okInt, checkedAt.UTC(), srv, strings.ToLower(strings.TrimSpace(domain)),
	)
	return err
}

// RealityPoolService coordinates CRUD and 16-concurrency batch TCP/TLS probing with SSRF protection.
type RealityPoolService struct {
	store    RealityDomainStore
	hub      *agenthub.Hub
	ssrfOpts agenthub.SSRFOptions
}

// NewRealityPoolService constructs a RealityPoolService.
func NewRealityPoolService(store RealityDomainStore, hub *agenthub.Hub, ssrfOpts ...agenthub.SSRFOptions) *RealityPoolService {
	var opt agenthub.SSRFOptions
	if len(ssrfOpts) > 0 {
		opt = ssrfOpts[0]
	}
	return &RealityPoolService{
		store:    store,
		hub:      hub,
		ssrfOpts: opt,
	}
}

func (s *RealityPoolService) Store() RealityDomainStore { return s.store }

// ValidateDomain checks domain syntax and blocks private/loopback/metadata SSRF targets.
func (s *RealityPoolService) ValidateDomain(ctx context.Context, domain string) error {
	return agenthub.ValidateDomainHost(ctx, domain, s.ssrfOpts)
}

// ProbeDomainsLocal performs concurrent SSRF-safe TCP + TLS 1.3 + ALPN h2 probing from Master.
func ProbeDomainsLocal(ctx context.Context, domains []string, concurrency int, timeout time.Duration, ssrfOpts ...agenthub.SSRFOptions) []agenthub.RealityProbeResult {
	var opt agenthub.SSRFOptions
	if len(ssrfOpts) > 0 {
		opt = ssrfOpts[0]
	}
	if concurrency <= 0 {
		concurrency = 16
	}
	if concurrency > 32 {
		concurrency = 32
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	results := make([]agenthub.RealityProbeResult, len(domains))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, d := range domains {
		wg.Add(1)
		go func(idx int, domain string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = probeSingleDomain(ctx, domain, timeout, opt)
		}(i, d)
	}
	wg.Wait()
	return results
}

func probeSingleDomain(ctx context.Context, domain string, timeout time.Duration, opt agenthub.SSRFOptions) agenthub.RealityProbeResult {
	res := agenthub.RealityProbeResult{Domain: domain, LatencyMs: -1}
	host := domain
	port := "443"
	if h, p, err := net.SplitHostPort(domain); err == nil {
		host = h
		port = p
	}
	if err := agenthub.ValidateDomainHost(ctx, host, opt); err != nil {
		res.Error = err.Error()
		return res
	}
	resolve := opt.Resolver
	if resolve == nil {
		resolve = net.DefaultResolver.LookupIPAddr
	}
	var dialAddr string
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		if agenthub.IsBlockedIP(ip, opt.AllowLoopback) {
			res.Error = agenthub.ErrSSRFBlocked.Error()
			return res
		}
		dialAddr = net.JoinHostPort(ip.String(), port)
	} else {
		pCtx, cancel := context.WithTimeout(ctx, timeout)
		ips, err := resolve(pCtx, host)
		cancel()
		if err != nil || len(ips) == 0 {
			res.Error = fmt.Sprintf("resolve failed: %v", err)
			return res
		}
		for _, a := range ips {
			if agenthub.IsBlockedIP(a.IP, opt.AllowLoopback) {
				res.Error = agenthub.ErrSSRFBlocked.Error()
				return res
			}
		}
		dialAddr = net.JoinHostPort(ips[0].IP.String(), port)
	}
	dialer := &net.Dialer{Timeout: timeout}
	start := time.Now()
	tlsCfg := &tls.Config{
		ServerName:         host,
		NextProtos:         []string{"h2", "http/1.1"},
		InsecureSkipVerify: opt.AllowLoopback, // only for local httptest TLS certificates
	}
	conn, err := tls.DialWithDialer(dialer, "tcp", dialAddr, tlsCfg)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer conn.Close()
	res.LatencyMs = time.Since(start).Milliseconds()
	st := conn.ConnectionState()
	res.TLS13 = st.Version == tls.VersionTLS13
	res.ALPN = st.NegotiatedProtocol
	res.H2 = st.NegotiatedProtocol == "h2"
	return res
}

// ProbeBatch probes requested domain IDs (or all enabled domains) via an online Agent or local SSRF-safe fallback.
func (s *RealityPoolService) ProbeBatch(ctx context.Context, serverID *int64, domainIDs []int64, concurrency, timeoutMs int) ([]agenthub.RealityProbeResult, error) {
	all, err := s.store.ListRealityDomains(ctx)
	if err != nil {
		return nil, err
	}
	wanted := make(map[int64]struct{}, len(domainIDs))
	for _, id := range domainIDs {
		wanted[id] = struct{}{}
	}
	targets := make([]string, 0, len(all))
	for _, r := range all {
		if len(wanted) > 0 {
			if _, ok := wanted[r.ID]; !ok {
				continue
			}
		} else if !r.Enabled {
			continue
		}
		targets = append(targets, r.Domain)
	}
	if len(targets) == 0 {
		return []agenthub.RealityProbeResult{}, nil
	}
	if concurrency <= 0 {
		concurrency = 16
	}
	if concurrency > 32 {
		concurrency = 32
	}
	if timeoutMs <= 0 {
		timeoutMs = 3000
	}

	var results []agenthub.RealityProbeResult
	var checkedBy *int64
	if serverID != nil && *serverID > 0 && s.hub != nil && s.hub.IsServerConnected(*serverID) {
		resp, err := s.hub.ProbeReality(ctx, *serverID, targets, concurrency, timeoutMs)
		if err != nil {
			return nil, err
		}
		results = resp.Results
		v := *serverID
		checkedBy = &v
	} else {
		results = ProbeDomainsLocal(ctx, targets, concurrency, time.Duration(timeoutMs)*time.Millisecond, s.ssrfOpts)
	}

	now := time.Now().UTC()
	for _, r := range results {
		_ = s.store.UpdateProbeResult(ctx, r.Domain, r.LatencyMs, r.TLS13, checkedBy, now)
	}
	return results, nil
}
