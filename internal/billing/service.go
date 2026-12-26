package billing

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/google/uuid"
)

const (
	defaultPollInterval = 15 * time.Second
	codeAlphabet        = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

// Service manages package templates, multi-package carpooling user instances,
// multiplier-aware billing, automatic expiry/exhaustion revocation or fallback
// downgrade, subscription node generation, and concurrency-safe redeem codes.
type Service struct {
	store         PackageStore
	pusher        AgentPusher
	rateLimitHook RateLimitHook
	nowFn         func() time.Time
	pollInterval  time.Duration

	hookMu             sync.RWMutex
	packageUpdateHook  func(ctx context.Context, pkg Package)
	dirtyMarker        func(ctx context.Context, serverIDs []int64, reason string) error
	postCommitDispatch func(fn func())

	reportsProcessed atomic.Uint64
	batchesCommitted atomic.Uint64
	batchErrors      atomic.Uint64
	totalDurationNs  atomic.Int64
}

// Option customizes a billing Service.
type Option func(*Service)

// WithClock overrides the clock (useful in deterministic tests).
func WithClock(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
		}
	}
}

// WithPollInterval configures the background enforcement patrol interval (default 15s).
func WithPollInterval(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.pollInterval = d
		}
	}
}

// WithRateLimitHook registers a listener notified on user package limit/status/package changes.
func WithRateLimitHook(h RateLimitHook) Option {
	return func(s *Service) {
		s.rateLimitHook = h
	}
}

// WithDirtyMarker registers an optional transactional hook called inside an active SQLite tx
// to persist durable rate-limit dirty markers before commit (R4-03).
func WithDirtyMarker(fn func(ctx context.Context, serverIDs []int64, reason string) error) Option {
	return func(s *Service) {
		s.dirtyMarker = fn
	}
}

// WithPostCommitDispatcher registers an optional async dispatcher for post-commit push work
// so tx commit hooks never block on remote network I/O (R4-03).
func WithPostCommitDispatcher(fn func(fn func())) Option {
	return func(s *Service) {
		s.postCommitDispatch = fn
	}
}

// SetDirtyMarker registers or replaces the transactional dirty marker hook thread-safely.
func (s *Service) SetDirtyMarker(fn func(ctx context.Context, serverIDs []int64, reason string) error) {
	s.hookMu.Lock()
	s.dirtyMarker = fn
	s.hookMu.Unlock()
}

func (s *Service) getDirtyMarker() func(ctx context.Context, serverIDs []int64, reason string) error {
	s.hookMu.RLock()
	fn := s.dirtyMarker
	s.hookMu.RUnlock()
	return fn
}

// SetPostCommitDispatcher registers or replaces the async post-commit dispatcher thread-safely.
func (s *Service) SetPostCommitDispatcher(fn func(fn func())) {
	s.hookMu.Lock()
	s.postCommitDispatch = fn
	s.hookMu.Unlock()
}

func (s *Service) getPostCommitDispatcher() func(fn func()) {
	s.hookMu.RLock()
	fn := s.postCommitDispatch
	s.hookMu.RUnlock()
	return fn
}

// WithPackageUpdateHook registers a listener notified after a package template is updated.
func WithPackageUpdateHook(fn func(ctx context.Context, pkg Package)) Option {
	return func(s *Service) {
		s.packageUpdateHook = fn
	}
}

// SetPackageUpdateHook registers or replaces the package update listener thread-safely.
func (s *Service) SetPackageUpdateHook(fn func(ctx context.Context, pkg Package)) {
	s.hookMu.Lock()
	s.packageUpdateHook = fn
	s.hookMu.Unlock()
}

// SetLifecycleTxHook registers a transactional hook invoked inside the SQLite write tx
// before commit on user_package delete/status_change/degrade/renew/reset transitions.
func (s *Service) SetLifecycleTxHook(fn LifecycleTxHook) {
	if hs, ok := s.store.(interface{ SetLifecycleTxHook(LifecycleTxHook) }); ok {
		hs.SetLifecycleTxHook(fn)
	}
}

// CurrentSyncSeq returns the current monotonic billing sync sequence number (0 if unsupported).
func (s *Service) CurrentSyncSeq(ctx context.Context) (int64, error) {
	if cs, ok := s.store.(interface{ CurrentSyncSeq(context.Context) (int64, error) }); ok {
		return cs.CurrentSyncSeq(ctx)
	}
	return 0, nil
}

// AcknowledgeDeltaConfigOp strictly acknowledges dispatched revocation tombstones and sync rows
// matching the exact (serverID, opID, appliedVersion).
func (s *Service) AcknowledgeDeltaConfigOp(ctx context.Context, serverID int64, opID string, appliedVersion int64) error {
	type deltaAckStore interface {
		AcknowledgeDeltaConfigOp(ctx context.Context, serverID int64, opID string, appliedVersion int64, now time.Time) (int64, error)
	}
	if das, ok := s.store.(deltaAckStore); ok {
		_, err := das.AcknowledgeDeltaConfigOp(ctx, serverID, opID, appliedVersion, s.now())
		return err
	}
	return nil
}

// AcknowledgeFullConfigSnapshot strictly validates version/hash and settles revocation tombstones
// created at or before snapshotSeq.
func (s *Service) AcknowledgeFullConfigSnapshot(ctx context.Context, serverID int64, appliedVersion int64, expectedVersion int64, configHash string, expectedHash string, snapshotSeq int64) error {
	type fullAckStore interface {
		AcknowledgeFullConfigSnapshot(ctx context.Context, serverID int64, appliedVersion int64, expectedVersion int64, configHash string, expectedHash string, snapshotSeq int64, now time.Time) (int64, error)
	}
	if fas, ok := s.store.(fullAckStore); ok {
		_, err := fas.AcknowledgeFullConfigSnapshot(ctx, serverID, appliedVersion, expectedVersion, configHash, expectedHash, snapshotSeq, s.now())
		return err
	}
	return nil
}

// IsCredentialAuthorizedOnTarget reports whether credentialEmail holds live valid authorization
// on (serverID, inboundTag) at time now.
func (s *Service) IsCredentialAuthorizedOnTarget(ctx context.Context, serverID int64, inboundTag, credentialEmail string, now time.Time) (bool, error) {
	type authStore interface {
		IsCredentialAuthorizedOnTarget(ctx context.Context, serverID int64, inboundTag, credentialEmail string, now time.Time) (bool, error)
	}
	if as, ok := s.store.(authStore); ok {
		return as.IsCredentialAuthorizedOnTarget(ctx, serverID, inboundTag, credentialEmail, now)
	}
	return false, nil
}

// PurgeServerSyncState removes or supersedes pending revocation tasks and sync rows for a deleted or non-Xray server.
func (s *Service) PurgeServerSyncState(ctx context.Context, serverID int64, deleteTasks bool, reason string) error {
	type purgeStore interface {
		PurgeServerSyncState(ctx context.Context, serverID int64, deleteTasks bool, reason string, now time.Time) error
	}
	if ps, ok := s.store.(purgeStore); ok {
		return ps.PurgeServerSyncState(ctx, serverID, deleteTasks, reason, s.now())
	}
	return nil
}

// ListActiveInboundCredentials exposes the canonical active credential query for an inbound.
func (s *Service) ListActiveInboundCredentials(ctx context.Context, inboundID int64, now time.Time) ([]ActiveInboundCredential, error) {
	type activeCredStore interface {
		ListActiveInboundCredentials(ctx context.Context, inboundID int64, now time.Time) ([]ActiveInboundCredential, error)
	}
	if acs, ok := s.store.(activeCredStore); ok {
		return acs.ListActiveInboundCredentials(ctx, inboundID, now)
	}
	return nil, errors.New("billing: store does not support ListActiveInboundCredentials")
}

// StatsMetrics returns batched stats.report billing telemetry plus sql.DB wait metrics when available.
func (s *Service) StatsMetrics() BatchMetrics {
	m := BatchMetrics{
		ReportsProcessed: s.reportsProcessed.Load(),
		BatchesCommitted: s.batchesCommitted.Load(),
		BatchErrors:      s.batchErrors.Load(),
		TotalDurationNs:  s.totalDurationNs.Load(),
	}
	if p, ok := s.store.(interface{ DBStats() sql.DBStats }); ok {
		ds := p.DBStats()
		m.DBWaitCount = ds.WaitCount
		m.DBWaitDurationNs = ds.WaitDuration.Nanoseconds()
	}
	return m
}

// NewService constructs a billing Service.
func NewService(store PackageStore, pusher AgentPusher, opts ...Option) *Service {
	s := &Service{
		store:        store,
		pusher:       pusher,
		nowFn:        func() time.Time { return time.Now().UTC() },
		pollInterval: defaultPollInterval,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

// ResolveMultiplier applies precedence:
// package_node_settings.multiplier_override (>= 0) > xray_inbounds.traffic_multiplier (>= 0) > 1.0.
func ResolveMultiplier(override, inboundDefault float64) float64 {
	if override >= 0 {
		return override
	}
	if inboundDefault >= 0 {
		return inboundDefault
	}
	return 1.0
}

// CalculateBilledBytes computes billed traffic bytes from raw up/down deltas, billing direction, and multiplier.
//   - "down": down_bytes * multiplier
//   - "both": (up_bytes + down_bytes) * multiplier
func CalculateBilledBytes(direction string, upBytes, downBytes int64, multiplier float64) int64 {
	if upBytes < 0 {
		upBytes = 0
	}
	if downBytes < 0 {
		downBytes = 0
	}
	if multiplier < 0 {
		multiplier = 1.0
	}
	var base int64
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case BillingDirectionDown:
		base = downBytes
	default:
		base = upBytes + downBytes
	}
	if base == 0 || multiplier == 0 {
		return 0
	}
	return int64(math.Round(float64(base) * multiplier))
}

// NextCycleResetAt computes the next monthly reset instant in UTC for the given mode and day.
// Days exceeding a target month's length are clamped to that month's last day (e.g. Jan 31 -> Feb 28/29).
func NextCycleResetAt(base time.Time, mode string, resetDay int) *time.Time {
	base = base.UTC()
	switch mode {
	case ResetModeNone, "":
		return nil
	case ResetModeBindDay:
		day := base.Day()
		targetMonth := time.Date(base.Year(), base.Month()+1, 1, base.Hour(), base.Minute(), base.Second(), 0, time.UTC)
		clamped := clampDay(targetMonth.Year(), targetMonth.Month(), day)
		res := time.Date(targetMonth.Year(), targetMonth.Month(), clamped, base.Hour(), base.Minute(), base.Second(), 0, time.UTC)
		return &res
	case ResetModeFixedDay:
		day := resetDay
		if day < 1 {
			day = 1
		}
		if day > 31 {
			day = 31
		}
		thisMonthDay := clampDay(base.Year(), base.Month(), day)
		candidate := time.Date(base.Year(), base.Month(), thisMonthDay, 0, 0, 0, 0, time.UTC)
		if candidate.After(base) {
			return &candidate
		}
		nextMonth := time.Date(base.Year(), base.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		nextDay := clampDay(nextMonth.Year(), nextMonth.Month(), day)
		res := time.Date(nextMonth.Year(), nextMonth.Month(), nextDay, 0, 0, 0, 0, time.UTC)
		return &res
	default:
		return nil
	}
}

func clampDay(year int, month time.Month, day int) int {
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > last {
		return last
	}
	if day < 1 {
		return 1
	}
	return day
}

func generateSecret(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func generateCodeString(prefix string, length int) (string, error) {
	b := make([]byte, length)
	max := big.NewInt(int64(len(codeAlphabet)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = codeAlphabet[n.Int64()]
	}
	raw := string(b)
	if prefix != "" {
		return strings.ToUpper(strings.TrimSpace(prefix)) + "-" + raw, nil
	}
	return raw, nil
}

func validatePackage(p *Package) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return fmt.Errorf("%w: package name is required", ErrInvalidInput)
	}
	if p.TrafficLimitBytes < 0 {
		return fmt.Errorf("%w: traffic_limit_bytes must be >= 0", ErrInvalidInput)
	}
	if p.BillingDirection == "" {
		p.BillingDirection = BillingDirectionBoth
	}
	if p.BillingDirection != BillingDirectionDown && p.BillingDirection != BillingDirectionBoth {
		return fmt.Errorf("%w: invalid billing_direction %q", ErrInvalidInput, p.BillingDirection)
	}
	if p.DurationDays < 0 {
		return fmt.Errorf("%w: duration_days must be >= 0", ErrInvalidInput)
	}
	if p.ResetMode == "" {
		p.ResetMode = ResetModeBindDay
	}
	if p.ResetMode != ResetModeNone && p.ResetMode != ResetModeBindDay && p.ResetMode != ResetModeFixedDay {
		return fmt.Errorf("%w: invalid reset_mode %q", ErrInvalidInput, p.ResetMode)
	}
	if p.ResetDay < 1 || p.ResetDay > 31 {
		p.ResetDay = 1
	}
	if p.SpeedLimitMbps < 0 {
		p.SpeedLimitMbps = 0
	}
	if p.DeviceLimit < 0 {
		p.DeviceLimit = 0
	}
	if p.OnlineIPLimit < 0 {
		p.OnlineIPLimit = 0
	}
	if p.IPExceedAction == "" {
		p.IPExceedAction = IPExceedReject
	}
	if p.IPExceedAction != IPExceedReject && p.IPExceedAction != IPExceedKickOldest {
		return fmt.Errorf("%w: invalid ip_exceed_action %q", ErrInvalidInput, p.IPExceedAction)
	}
	if p.ForwardMultiplier <= 0 {
		p.ForwardMultiplier = 1.0
	}
	if p.FallbackPackageID != nil && *p.FallbackPackageID > 0 && p.ID > 0 && *p.FallbackPackageID == p.ID {
		return fmt.Errorf("%w: fallback_package_id cannot reference itself", ErrInvalidInput)
	}
	if p.ClientTemplates == nil {
		p.ClientTemplates = make(map[string]string)
	} else {
		cleaned := make(map[string]string, len(p.ClientTemplates))
		for k, v := range p.ClientTemplates {
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.TrimSpace(v)
			if key != "" && val != "" {
				cleaned[key] = val
			}
		}
		p.ClientTemplates = cleaned
	}
	if p.AllowedForwardChains == nil {
		p.AllowedForwardChains = []string{}
	} else {
		seen := make(map[string]struct{}, len(p.AllowedForwardChains))
		cleaned := make([]string, 0, len(p.AllowedForwardChains))
		for _, item := range p.AllowedForwardChains {
			v := strings.TrimSpace(item)
			if v == "" {
				continue
			}
			if _, dup := seen[v]; !dup {
				seen[v] = struct{}{}
				cleaned = append(cleaned, v)
			}
		}
		p.AllowedForwardChains = cleaned
	}
	return nil
}

// CreatePackage validates and persists a new package template.
func (s *Service) CreatePackage(ctx context.Context, p Package) (Package, error) {
	if err := validatePackage(&p); err != nil {
		return Package{}, err
	}
	if p.FallbackPackageID != nil && *p.FallbackPackageID > 0 {
		if _, err := s.store.GetPackage(ctx, *p.FallbackPackageID); err != nil {
			return Package{}, fmt.Errorf("%w: fallback package %d not found", ErrInvalidInput, *p.FallbackPackageID)
		}
	}
	return s.store.CreatePackage(ctx, p)
}

// UpdatePackage validates and updates an existing package template.
func (s *Service) UpdatePackage(ctx context.Context, p Package) (Package, error) {
	if p.ID <= 0 {
		return Package{}, fmt.Errorf("%w: package id is required", ErrInvalidInput)
	}
	if err := validatePackage(&p); err != nil {
		return Package{}, err
	}
	if p.FallbackPackageID != nil && *p.FallbackPackageID > 0 {
		if _, err := s.store.GetPackage(ctx, *p.FallbackPackageID); err != nil {
			return Package{}, fmt.Errorf("%w: fallback package %d not found", ErrInvalidInput, *p.FallbackPackageID)
		}
	}
	prevPkg, _ := s.store.GetPackage(ctx, p.ID)
	var oldTargets []InboundTarget
	if prevPkg.ID > 0 && prevPkg.Enabled {
		oldTargets, _ = s.store.GetInboundTargets(ctx, p.ID)
	}
	updated, err := s.store.UpdatePackage(ctx, p)
	if err != nil {
		return Package{}, err
	}
	s.hookMu.RLock()
	hook := s.packageUpdateHook
	s.hookMu.RUnlock()
	if hook != nil {
		hook(ctx, updated)
	}
	var newTargets []InboundTarget
	if updated.Enabled {
		newTargets, _ = s.store.GetInboundTargets(ctx, updated.ID)
	}
	removed := diffTargets(oldTargets, newTargets)
	added := diffTargets(newTargets, oldTargets)
	if len(removed) > 0 || len(added) > 0 {
		s.syncPackageTargetsAfterChange(ctx, updated.ID, newTargets, removed, added)
	}
	limitsOrNodesChanged := prevPkg.ID == 0 ||
		prevPkg.SpeedLimitMbps != updated.SpeedLimitMbps ||
		prevPkg.DeviceLimit != updated.DeviceLimit ||
		prevPkg.OnlineIPLimit != updated.OnlineIPLimit ||
		prevPkg.IPExceedAction != updated.IPExceedAction ||
		prevPkg.BindAllNodes != updated.BindAllNodes ||
		prevPkg.Enabled != updated.Enabled
	if limitsOrNodesChanged {
		s.notifyPackageLimitsOrNodesChanged(ctx, updated.ID, oldTargets, newTargets)
	}
	return updated, nil
}

// DeletePackage deletes a package template by ID.
func (s *Service) DeletePackage(ctx context.Context, id int64) error {
	return s.store.DeletePackage(ctx, id)
}

// GetPackage fetches a single package template by ID.
func (s *Service) GetPackage(ctx context.Context, id int64) (Package, error) {
	return s.store.GetPackage(ctx, id)
}

// ListPackages lists all package templates.
func (s *Service) ListPackages(ctx context.Context, includeDisabled bool) ([]Package, error) {
	return s.store.ListPackages(ctx, includeDisabled)
}

// SetPackageNodes replaces the node bindings, custom names, sort orders, multipliers, and speed overrides for a package.
func (s *Service) SetPackageNodes(ctx context.Context, packageID int64, nodes []PackageNodeSetting) error {
	if packageID <= 0 {
		return fmt.Errorf("%w: package_id is required", ErrInvalidInput)
	}
	for i := range nodes {
		if nodes[i].InboundID <= 0 {
			return fmt.Errorf("%w: inbound_id must be > 0", ErrInvalidInput)
		}
		if nodes[i].MultiplierOverride < -1 {
			nodes[i].MultiplierOverride = -1
		}
		if nodes[i].SpeedOverrideMbps < -1 {
			nodes[i].SpeedOverrideMbps = -1
		}
	}
	pkg, _ := s.store.GetPackage(ctx, packageID)
	var oldTargets []InboundTarget
	if pkg.ID > 0 && pkg.Enabled {
		oldTargets, _ = s.store.GetInboundTargets(ctx, packageID)
	}
	if err := s.store.ReplacePackageNodes(ctx, packageID, nodes); err != nil {
		return err
	}
	var newTargets []InboundTarget
	if pkg.ID > 0 && pkg.Enabled {
		newTargets, _ = s.store.GetInboundTargets(ctx, packageID)
	}
	removed := diffTargets(oldTargets, newTargets)
	added := diffTargets(newTargets, oldTargets)
	if len(removed) > 0 || len(added) > 0 {
		s.syncPackageTargetsAfterChange(ctx, packageID, newTargets, removed, added)
	}
	s.notifyPackageLimitsOrNodesChanged(ctx, packageID, oldTargets, newTargets)
	return nil
}

func (s *Service) syncPackageTargetsAfterChange(ctx context.Context, packageID int64, allNewTargets, removed, added []InboundTarget) {
	if s.pusher == nil {
		return
	}
	if len(removed) > 0 {
		for _, sid := range uniqueServerIDs(removed) {
			_ = s.ReplayPendingRevocations(ctx, sid)
		}
	}
	if len(added) > 0 {
		all, err := s.store.ListUserPackages(ctx, "")
		if err != nil {
			return
		}
		for _, up := range all {
			if up.PackageID != packageID || (up.Status != StatusActive && up.Status != StatusDegraded) {
				continue
			}
			if allApplied, _ := s.syncUpsertTargetsDetailed(ctx, up, allNewTargets, added); allApplied {
				_ = s.store.SetUserPackageCredentialsSynced(ctx, up.ID, true)
			}
		}
	}
}

func (s *Service) notifyPackageLimitsOrNodesChanged(ctx context.Context, packageID int64, oldTargets, newTargets []InboundTarget) {
	if s.rateLimitHook == nil {
		return
	}
	srvSet := make(map[int64]struct{}, len(oldTargets)+len(newTargets))
	for _, t := range oldTargets {
		if t.ServerID > 0 {
			srvSet[t.ServerID] = struct{}{}
		}
	}
	for _, t := range newTargets {
		if t.ServerID > 0 {
			srvSet[t.ServerID] = struct{}{}
		}
	}
	serverIDs := make([]int64, 0, len(srvSet))
	for sid := range srvSet {
		serverIDs = append(serverIDs, sid)
	}
	sort.Slice(serverIDs, func(i, j int) bool { return serverIDs[i] < serverIDs[j] })

	var (
		emails []string
		upIDs  []int64
	)
	if all, err := s.store.ListUserPackages(ctx, ""); err == nil {
		for _, up := range all {
			if up.PackageID == packageID && (up.Status == StatusActive || up.Status == StatusDegraded) {
				emails = append(emails, up.CredentialEmail)
				upIDs = append(upIDs, up.ID)
			}
		}
	}

	if sh, ok := s.rateLimitHook.(ServerRateLimitHook); ok {
		_ = sh.OnPackageLimitsOrNodesChanged(ctx, packageID, serverIDs, emails)
		return
	}
	for _, upID := range upIDs {
		_ = s.rateLimitHook.OnUserPackageChanged(ctx, upID)
	}
}

// ListPackageNodes lists runtime effective package node settings (excluding enabled=0 overrides on bind_all packages).
func (s *Service) ListPackageNodes(ctx context.Context, packageID int64) ([]InboundNodeInfo, error) {
	return s.store.ListPackageNodes(ctx, packageID)
}

// ListPackageNodesAdmin lists all candidate/configured package node settings including explicit enabled=0 overrides (P1-05).
func (s *Service) ListPackageNodesAdmin(ctx context.Context, packageID int64) ([]InboundNodeInfo, error) {
	type adminNodesStore interface {
		ListPackageNodesAdmin(ctx context.Context, packageID int64) ([]InboundNodeInfo, error)
	}
	if ans, ok := s.store.(adminNodesStore); ok {
		return ans.ListPackageNodesAdmin(ctx, packageID)
	}
	return s.store.ListPackageNodes(ctx, packageID)
}

// BindUserPackage binds a new independent UserPackage instance to a user (supports multi-package carpooling).
// If CredentialUUID is provided (e.g. legacy migration), it is preserved; otherwise a new UUIDv4 is generated.
func (s *Service) BindUserPackage(ctx context.Context, req BindUserPackageRequest) (UserPackage, error) {
	username := strings.TrimSpace(req.Username)
	if username == "" {
		return UserPackage{}, fmt.Errorf("%w: username is required", ErrInvalidInput)
	}
	if req.PackageID <= 0 {
		return UserPackage{}, fmt.Errorf("%w: package_id is required", ErrInvalidInput)
	}
	pkg, err := s.store.GetPackage(ctx, req.PackageID)
	if err != nil {
		return UserPackage{}, err
	}
	if !pkg.Enabled {
		return UserPackage{}, ErrPackageDisabled
	}

	credUUID := strings.TrimSpace(req.CredentialUUID)
	if credUUID == "" {
		credUUID = uuid.NewString()
	}
	credSecret := strings.TrimSpace(req.CredentialSecret)
	if credSecret == "" {
		credSecret, err = generateSecret(18)
		if err != nil {
			return UserPackage{}, err
		}
	}

	now := s.now()
	var expPtr *time.Time
	if req.ExpiresAt != nil && !req.ExpiresAt.IsZero() {
		t := req.ExpiresAt.UTC()
		expPtr = &t
	} else {
		days := pkg.DurationDays
		if req.DurationDays != nil {
			days = *req.DurationDays
		}
		if days > 0 {
			t := now.Add(time.Duration(days) * 24 * time.Hour)
			expPtr = &t
		}
	}

	speedOverride := -1.0
	if req.SpeedOverrideMbps != nil {
		speedOverride = *req.SpeedOverrideMbps
	}
	deviceOverride := -1
	if req.DeviceOverride != nil {
		deviceOverride = *req.DeviceOverride
	}
	onlineIPOverride := -1
	if req.OnlineIPOverride != nil {
		onlineIPOverride = *req.OnlineIPOverride
	}
	resetAt := NextCycleResetAt(now, pkg.ResetMode, pkg.ResetDay)

	subShortCode := strings.TrimSpace(req.SubShortCode)
	if subShortCode == "" {
		code, cerr := generateCodeString("", 10)
		if cerr != nil {
			return UserPackage{}, cerr
		}
		subShortCode = strings.ToLower(code)
	}
	up := UserPackage{
		Username:          username,
		PackageID:         pkg.ID,
		Label:             strings.TrimSpace(req.Label),
		CredentialUUID:    credUUID,
		CredentialSecret:  credSecret,
		Status:            StatusActive,
		TrafficLimitBytes: req.TrafficLimitBytes,
		SpeedOverrideMbps: speedOverride,
		DeviceOverride:    deviceOverride,
		OnlineIPOverride:  onlineIPOverride,
		SubShortCode:      subShortCode,
		StartedAt:         now,
		ExpiresAt:         expPtr,
		CycleResetAt:      resetAt,
		CredentialsSynced: false,
	}
	created, err := s.store.CreateUserPackage(ctx, up)
	if err != nil {
		return UserPackage{}, err
	}

	if allApplied, _ := s.syncUpsertCredentialsDetailed(ctx, created, pkg.ID); allApplied {
		created.CredentialsSynced = true
		_ = s.store.SetUserPackageCredentialsSynced(ctx, created.ID, true)
	}
	if s.rateLimitHook != nil {
		_ = s.rateLimitHook.OnUserPackageChanged(ctx, created.ID)
	}
	return created, nil
}

// GetUserPackage returns a single UserPackage instance.
func (s *Service) GetUserPackage(ctx context.Context, id int64) (UserPackage, error) {
	return s.store.GetUserPackage(ctx, id)
}

// GetUserPackageByShortCode resolves a single UserPackage by its standalone sub_short_code.
func (s *Service) GetUserPackageByShortCode(ctx context.Context, shortCode string) (UserPackage, error) {
	type shortCodeStore interface {
		GetUserPackageByShortCode(ctx context.Context, shortCode string) (UserPackage, error)
	}
	if sc, ok := s.store.(shortCodeStore); ok {
		return sc.GetUserPackageByShortCode(ctx, shortCode)
	}
	code := strings.TrimSpace(shortCode)
	if code == "" {
		return UserPackage{}, ErrNotFound
	}
	all, err := s.store.ListUserPackages(ctx, "")
	if err != nil {
		return UserPackage{}, err
	}
	for _, up := range all {
		if up.SubShortCode == code {
			return up, nil
		}
	}
	return UserPackage{}, ErrNotFound
}

// ResetUserPackageCredentials rotates CredentialUUID and CredentialSecret (and optionally SubShortCode),
// then pushes updated credentials to all servers bound to the package.
func (s *Service) ResetUserPackageCredentials(ctx context.Context, id int64, rotateShortCode bool) (UserPackage, error) {
	up, err := s.store.GetUserPackage(ctx, id)
	if err != nil {
		return UserPackage{}, err
	}
	newUUID := uuid.NewString()
	newSecret, err := generateSecret(18)
	if err != nil {
		return UserPackage{}, err
	}
	var newShort *string
	if rotateShortCode {
		code, cerr := generateCodeString("", 10)
		if cerr != nil {
			return UserPackage{}, cerr
		}
		lower := strings.ToLower(code)
		newShort = &lower
	}

	type credStore interface {
		UpdateUserPackageCredentials(ctx context.Context, id int64, newUUID, newSecret string, newShortCode *string) (UserPackage, error)
	}
	var updated UserPackage
	if cs, ok := s.store.(credStore); ok {
		updated, err = cs.UpdateUserPackageCredentials(ctx, id, newUUID, newSecret, newShort)
		if err != nil {
			return UserPackage{}, err
		}
	} else {
		up.CredentialUUID = newUUID
		up.CredentialSecret = newSecret
		if newShort != nil {
			up.SubShortCode = *newShort
		}
		up.CredentialsSynced = false
		updated, err = s.store.UpdateUserPackage(ctx, up)
		if err != nil {
			return UserPackage{}, err
		}
	}

	if updated.Status == StatusActive || updated.Status == StatusDegraded {
		if allApplied, _ := s.syncUpsertCredentialsDetailed(ctx, updated, updated.PackageID); allApplied {
			updated.CredentialsSynced = true
			_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, true)
		}
		if s.rateLimitHook != nil {
			_ = s.rateLimitHook.OnUserPackageChanged(ctx, updated.ID)
		}
	}
	return updated, nil
}

// FixAllUserPackageCycles repairs missing or lagging cycle_reset_at timestamps for all packages
// whose reset_mode is not "none". Returns the number of user packages updated.
func (s *Service) FixAllUserPackageCycles(ctx context.Context) (int, error) {
	now := s.now()
	all, err := s.store.ListUserPackages(ctx, "")
	if err != nil {
		return 0, err
	}
	pkgCache := make(map[int64]Package)
	fixed := 0
	for _, up := range all {
		if up.Status != StatusActive && up.Status != StatusDegraded && up.Status != StatusExhausted {
			continue
		}
		pkg, ok := pkgCache[up.PackageID]
		if !ok {
			pkg, err = s.store.GetPackage(ctx, up.PackageID)
			if err != nil {
				continue
			}
			pkgCache[up.PackageID] = pkg
		}
		if pkg.ResetMode == ResetModeNone || pkg.ResetMode == "" {
			continue
		}
		if up.CycleResetAt != nil && up.CycleResetAt.After(now) {
			continue
		}
		base := up.StartedAt
		if up.CycleResetAt != nil && !up.CycleResetAt.IsZero() {
			base = *up.CycleResetAt
		}
		if base.IsZero() {
			base = now
		}
		var next *time.Time
		for i := 0; i < 240; i++ {
			cand := NextCycleResetAt(base, pkg.ResetMode, pkg.ResetDay)
			if cand == nil {
				break
			}
			if cand.After(now) {
				next = cand
				break
			}
			base = *cand
		}
		if next == nil {
			next = NextCycleResetAt(now, pkg.ResetMode, pkg.ResetDay)
		}
		if next == nil {
			continue
		}
		type cycleResetStore interface {
			UpdateUserPackageCycleReset(ctx context.Context, id int64, cycleResetAt *time.Time, now time.Time) error
		}
		if cs, ok := s.store.(cycleResetStore); ok {
			if err := cs.UpdateUserPackageCycleReset(ctx, up.ID, next, now); err != nil {
				return fixed, err
			}
		} else {
			up.CycleResetAt = next
			if _, err := s.store.UpdateUserPackage(ctx, up); err != nil {
				return fixed, err
			}
		}
		fixed++
	}
	return fixed, nil
}

// ListUserPackages lists user packages for a given username (or all if empty; callers must enforce auth).
func (s *Service) ListUserPackages(ctx context.Context, username string) ([]UserPackage, error) {
	return s.store.ListUserPackages(ctx, username)
}

// UpdateUserPackage patches ONLY explicitly requested metadata fields on a UserPackage
// (never overwriting concurrent status/package_id/degraded_to_id/cycle_reset_at/credentials_synced)
// and executes explicit status changes through a dedicated CAS-guarded transition (P0-08).
func (s *Service) UpdateUserPackage(ctx context.Context, id int64, req UpdateUserPackageRequest) (UserPackage, error) {
	if req.TrafficLimitBytes != nil && *req.TrafficLimitBytes < 0 {
		return UserPackage{}, fmt.Errorf("%w: traffic_limit_bytes must be >= 0", ErrInvalidInput)
	}
	var desiredStatus *string
	if req.Status != nil {
		st := strings.TrimSpace(*req.Status)
		switch st {
		case StatusActive, StatusExpired, StatusExhausted, StatusDisabled, StatusDegraded:
			desiredStatus = &st
		default:
			return UserPackage{}, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, st)
		}
	}
	limitChanged := req.SpeedOverrideMbps != nil || req.DeviceOverride != nil || req.OnlineIPOverride != nil
	now := s.now()

	type patchStore interface {
		PatchUserPackageMetadata(ctx context.Context, id int64, req UpdateUserPackageRequest, now time.Time) (UserPackage, error)
		SetUserPackageStatusCAS(ctx context.Context, id int64, prevStatus, newStatus string, now time.Time) (UserPackage, bool, error)
	}
	var (
		updated    UserPackage
		prevStatus string
		statusChg  bool
		err        error
	)
	if ps, ok := s.store.(patchStore); ok {
		updated, err = ps.PatchUserPackageMetadata(ctx, id, req, now)
		if err != nil {
			return UserPackage{}, err
		}
		prevStatus = updated.Status
		if desiredStatus != nil && *desiredStatus != updated.Status {
			updated, statusChg, err = ps.SetUserPackageStatusCAS(ctx, id, prevStatus, *desiredStatus, now)
			if err != nil {
				return UserPackage{}, err
			}
		}
	} else {
		up, gerr := s.store.GetUserPackage(ctx, id)
		if gerr != nil {
			return UserPackage{}, gerr
		}
		prevStatus = up.Status
		if req.Label != nil {
			up.Label = strings.TrimSpace(*req.Label)
		}
		if req.TrafficLimitBytes != nil {
			up.TrafficLimitBytes = *req.TrafficLimitBytes
		}
		if req.ClearExpiresAt {
			up.ExpiresAt = nil
		} else if req.ExpiresAt != nil {
			t := req.ExpiresAt.UTC()
			up.ExpiresAt = &t
		}
		if req.SpeedOverrideMbps != nil {
			up.SpeedOverrideMbps = *req.SpeedOverrideMbps
		}
		if req.DeviceOverride != nil {
			up.DeviceOverride = *req.DeviceOverride
		}
		if req.OnlineIPOverride != nil {
			up.OnlineIPOverride = *req.OnlineIPOverride
		}
		if req.SubShortCode != nil {
			up.SubShortCode = strings.TrimSpace(*req.SubShortCode)
		}
		if desiredStatus != nil {
			up.Status = *desiredStatus
		}
		updated, err = s.store.UpdateUserPackage(ctx, up)
		if err != nil {
			return UserPackage{}, err
		}
		statusChg = prevStatus != updated.Status
	}

	if statusChg {
		if updated.Status == StatusDisabled || updated.Status == StatusExpired || updated.Status == StatusExhausted {
			targets, _ := s.store.GetInboundTargets(ctx, updated.PackageID)
			var pendingTasks []CredentialRevocationTask
			if rls, ok := s.store.(interface {
				ListPendingRevocations(context.Context, int64) ([]CredentialRevocationTask, error)
			}); ok {
				if allPending, err := rls.ListPendingRevocations(ctx, 0); err == nil {
					for _, t := range allPending {
						if t.UserPackageID == updated.ID && t.CredentialEmail == updated.CredentialEmail {
							pendingTasks = append(pendingTasks, t)
						}
					}
				}
			}
			allApplied, pushErr := s.syncRemoveCredentialsDetailed(ctx, updated.ID, updated.CredentialEmail, targets, targets)
			if s.pusher != nil && len(pendingTasks) > 0 {
				s.updateDegradeTaskOutcomes(ctx, updated.ID, updated.CredentialEmail, pendingTasks, pushErr, allApplied, now)
			}
			updated.CredentialsSynced = allApplied
			_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, allApplied)
			if s.rateLimitHook != nil {
				_ = s.rateLimitHook.OnUserPackageRemoved(ctx, updated.CredentialEmail, uniqueServerIDs(targets))
			}
		} else if updated.Status == StatusActive || updated.Status == StatusDegraded {
			allApplied, _ := s.syncUpsertCredentialsDetailed(ctx, updated, updated.PackageID)
			updated.CredentialsSynced = allApplied
			_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, allApplied)
			if s.rateLimitHook != nil {
				_ = s.rateLimitHook.OnUserPackageChanged(ctx, updated.ID)
			}
		}
	} else if limitChanged && s.rateLimitHook != nil {
		_ = s.rateLimitHook.OnUserPackageChanged(ctx, updated.ID)
	}
	return updated, nil
}

// RenewUserPackage extends expiry/quota and restores expired/exhausted/degraded instances to active.
func (s *Service) RenewUserPackage(ctx context.Context, id int64, req RenewUserPackageRequest) (UserPackage, error) {
	if req.AddDays < 0 || req.AddTraffic < 0 {
		return UserPackage{}, fmt.Errorf("%w: add_days and add_traffic_bytes must be >= 0", ErrInvalidInput)
	}
	now := s.now()
	var (
		updated    UserPackage
		prevStatus string
		err        error
	)
	type atomicRenewStore interface {
		RenewUserPackageAtomic(ctx context.Context, id int64, addDays int, addTraffic int64, resetUsage bool, now time.Time) (UserPackage, string, error)
	}
	if ars, ok := s.store.(atomicRenewStore); ok {
		updated, prevStatus, err = ars.RenewUserPackageAtomic(ctx, id, req.AddDays, req.AddTraffic, req.ResetUsage, now)
		if err != nil {
			return UserPackage{}, err
		}
	} else {
		up, gerr := s.store.GetUserPackage(ctx, id)
		if gerr != nil {
			return UserPackage{}, gerr
		}
		pkg, perr := s.store.GetPackage(ctx, up.PackageID)
		if perr != nil {
			return UserPackage{}, perr
		}
		prevStatus = up.Status
		applyRenewFields(&up, pkg, req.AddDays, req.AddTraffic, req.ResetUsage, now)
		updated, err = s.store.UpdateUserPackage(ctx, up)
		if err != nil {
			return UserPackage{}, err
		}
	}
	if updated.Status == StatusActive && (prevStatus != StatusActive || !updated.CredentialsSynced) {
		if allApplied, _ := s.syncUpsertCredentialsDetailed(ctx, updated, updated.PackageID); allApplied {
			updated.CredentialsSynced = true
			_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, true)
		}
	}
	if s.rateLimitHook != nil {
		_ = s.rateLimitHook.OnUserPackageChanged(ctx, updated.ID)
	}
	return updated, nil
}

func applyRenewFields(up *UserPackage, pkg Package, addDays int, addTraffic int64, resetUsage bool, now time.Time) {
	if addDays > 0 {
		base := now
		if up.ExpiresAt != nil && up.ExpiresAt.After(now) {
			base = *up.ExpiresAt
		}
		if pkg.NaturalDayRenew {
			dayStart := time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, time.UTC)
			var nextExp time.Time
			if addDays%30 == 0 {
				months := addDays / 30
				targetMonth := time.Date(dayStart.Year(), dayStart.Month()+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
				clamped := clampDay(targetMonth.Year(), targetMonth.Month(), dayStart.Day())
				nextExp = time.Date(targetMonth.Year(), targetMonth.Month(), clamped, 0, 0, 0, 0, time.UTC)
			} else {
				nextExp = dayStart.AddDate(0, 0, addDays)
			}
			if !nextExp.After(now) {
				nextExp = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
			}
			up.ExpiresAt = &nextExp
		} else {
			nextExp := base.Add(time.Duration(addDays) * 24 * time.Hour)
			up.ExpiresAt = &nextExp
		}
	}
	if up.CycleResetAt == nil && pkg.ResetMode != ResetModeNone && pkg.ResetMode != "" {
		up.CycleResetAt = NextCycleResetAt(now, pkg.ResetMode, pkg.ResetDay)
	}
	if addTraffic > 0 {
		if up.TrafficLimitBytes > 0 {
			up.TrafficLimitBytes += addTraffic
		} else if pkg.TrafficLimitBytes > 0 {
			up.TrafficLimitBytes = pkg.TrafficLimitBytes + addTraffic
		} else {
			up.TrafficLimitBytes = addTraffic
		}
	}
	if resetUsage {
		up.TrafficUsedUp = 0
		up.TrafficUsedDown = 0
		up.TrafficBilled = 0
	}
	effLimit := EffectiveTrafficLimit(up.TrafficLimitBytes, pkg.TrafficLimitBytes)
	up.EffectiveLimit = effLimit
	notExpired := up.ExpiresAt == nil || up.ExpiresAt.After(now)
	notExhausted := effLimit == 0 || up.TrafficBilled < effLimit
	if notExpired && notExhausted && (up.Status == StatusExpired || up.Status == StatusExhausted || up.Status == StatusDegraded) {
		up.Status = StatusActive
		up.CredentialsSynced = false
	}
}

// DeleteUserPackage atomically records durable revocation tombstones for all servers/inbounds
// carrying the package's credentials, deletes the instance, and pushes removals to online servers (P0-07).
func (s *Service) DeleteUserPackage(ctx context.Context, id int64) error {
	now := s.now()
	type revokeDeleteStore interface {
		DeleteUserPackageWithRevocations(ctx context.Context, id int64, now time.Time) (UserPackage, []InboundTarget, []CredentialRevocationTask, error)
	}
	if rds, ok := s.store.(revokeDeleteStore); ok {
		up, targets, tasks, err := rds.DeleteUserPackageWithRevocations(ctx, id, now)
		if err != nil {
			return err
		}
		if s.pusher != nil && len(targets) > 0 {
			s.dispatchAndRecordRevocations(ctx, up.CredentialEmail, targets, tasks, now)
		}
		if s.rateLimitHook != nil {
			_ = s.rateLimitHook.OnUserPackageRemoved(ctx, up.CredentialEmail, uniqueServerIDs(targets))
		}
		return nil
	}
	up, err := s.store.GetUserPackage(ctx, id)
	if err != nil {
		return err
	}
	targets, _ := s.store.GetInboundTargets(ctx, up.PackageID)
	_ = s.syncRemoveCredentials(ctx, up.CredentialEmail, targets)
	if s.rateLimitHook != nil {
		_ = s.rateLimitHook.OnUserPackageRemoved(ctx, up.CredentialEmail, uniqueServerIDs(targets))
	}
	return s.store.DeleteUserPackage(ctx, id)
}

func (s *Service) dispatchAndRecordRevocations(ctx context.Context, email string, targets []InboundTarget, tasks []CredentialRevocationTask, now time.Time) error {
	if s.pusher == nil || len(targets) == 0 {
		return nil
	}
	type taskDispatchOutcomeStore interface {
		UpdateRevocationTaskDispatchOutcome(ctx context.Context, id int64, status string, requiredVersion int64, dispatchedOpID string, dispatchedVersion int64, lastError string, now time.Time) error
	}
	type taskOutcomeStore interface {
		UpdateRevocationTaskOutcome(ctx context.Context, id int64, status string, requiredVersion int64, lastError string, now time.Time) error
	}
	tdos, hasDispatchStore := s.store.(taskDispatchOutcomeStore)
	tos, hasTaskStore := s.store.(taskOutcomeStore)
	recordOutcome := func(id int64, status string, reqVer int64, opID string, dispVer int64, msg string) {
		if hasDispatchStore {
			_ = tdos.UpdateRevocationTaskDispatchOutcome(ctx, id, status, reqVer, opID, dispVer, msg, now)
			return
		}
		if hasTaskStore {
			_ = tos.UpdateRevocationTaskOutcome(ctx, id, status, reqVer, msg, now)
		}
	}
	if cp, ok := s.pusher.(ConfirmedAgentPusher); ok {
		outcomes, err := cp.RemoveUserFromServersConfirmed(ctx, email, targets)
		firstErr := err
		for _, task := range tasks {
			oc, hasOC := outcomes[task.ServerID]
			opID := strings.TrimSpace(oc.OpID)
			dispVer := int64(0)
			if opID != "" && oc.Version > 0 {
				dispVer = oc.Version
			}
			switch {
			case hasOC && oc.Applied && oc.Err == nil:
				recordOutcome(task.ID, RevocationApplied, oc.Version, opID, dispVer, "")
			case hasOC && oc.Queued:
				msg := ""
				if oc.Err != nil {
					msg = oc.Err.Error()
					if firstErr == nil {
						firstErr = oc.Err
					}
				} else if firstErr == nil {
					firstErr = fmt.Errorf("billing: revocation queued on server %d", task.ServerID)
				}
				recordOutcome(task.ID, RevocationDispatched, oc.Version, opID, dispVer, msg)
			default:
				msg := ""
				if hasOC && oc.Err != nil {
					msg = oc.Err.Error()
					if firstErr == nil {
						firstErr = oc.Err
					}
				} else if err != nil {
					msg = err.Error()
				} else if firstErr == nil {
					firstErr = fmt.Errorf("billing: revocation unconfirmed on server %d", task.ServerID)
					msg = firstErr.Error()
				}
				recordOutcome(task.ID, RevocationFailed, oc.Version, opID, dispVer, msg)
			}
		}
		return firstErr
	}
	err := s.pusher.RemoveUserFromServers(ctx, email, targets)
	for _, task := range tasks {
		if err == nil {
			recordOutcome(task.ID, RevocationApplied, task.RequiredVersion, "", 0, "")
		} else {
			recordOutcome(task.ID, RevocationFailed, task.RequiredVersion, "", 0, err.Error())
		}
	}
	return err
}

// ReplayPendingRevocations replays durable pending/dispatched/failed credential revocation
// tombstones (for serverID > 0, or all servers when serverID == 0). Before dispatching any
// revocation, it re-checks live authorization and supersedes stale tombstones so renewed
// or re-enabled users are never mistakenly removed.
func (s *Service) ReplayPendingRevocations(ctx context.Context, serverID int64) error {
	if s.pusher == nil {
		return nil
	}
	type revokeListStore interface {
		ListPendingRevocations(ctx context.Context, serverID int64) ([]CredentialRevocationTask, error)
	}
	type authCheckStore interface {
		IsCredentialAuthorizedOnTarget(ctx context.Context, serverID int64, inboundTag, credentialEmail string, now time.Time) (bool, error)
	}
	type taskSupersededStore interface {
		IsRevocationTaskSuperseded(ctx context.Context, task CredentialRevocationTask, now time.Time) (bool, string, error)
	}
	type taskDispatchOutcomeStore interface {
		UpdateRevocationTaskDispatchOutcome(ctx context.Context, id int64, status string, requiredVersion int64, dispatchedOpID string, dispatchedVersion int64, lastError string, now time.Time) error
	}
	type taskOutcomeStore interface {
		UpdateRevocationTaskOutcome(ctx context.Context, id int64, status string, requiredVersion int64, lastError string, now time.Time) error
	}
	rls, ok := s.store.(revokeListStore)
	if !ok {
		return nil
	}
	tasks, err := rls.ListPendingRevocations(ctx, serverID)
	if err != nil || len(tasks) == 0 {
		return err
	}
	now := s.now()
	tss, hasSupersededCheck := s.store.(taskSupersededStore)
	acs, hasAuthCheck := s.store.(authCheckStore)
	tdos, hasDispatchStore := s.store.(taskDispatchOutcomeStore)
	tos, hasTaskStore := s.store.(taskOutcomeStore)
	markSuperseded := func(task CredentialRevocationTask, reason string) {
		if reason == "" {
			reason = "superseded_by_reauth"
		}
		if hasDispatchStore {
			_ = tdos.UpdateRevocationTaskDispatchOutcome(ctx, task.ID, RevocationSuperseded, task.RequiredVersion, "", 0, reason, now)
			return
		}
		if hasTaskStore {
			_ = tos.UpdateRevocationTaskOutcome(ctx, task.ID, RevocationSuperseded, task.RequiredVersion, reason, now)
		}
	}
	type groupKey struct {
		serverID int64
		email    string
	}
	order := make([]groupKey, 0)
	grouped := make(map[groupKey][]CredentialRevocationTask)
	for _, t := range tasks {
		if hasSupersededCheck {
			if superseded, reason, serr := tss.IsRevocationTaskSuperseded(ctx, t, now); serr == nil && superseded {
				markSuperseded(t, reason)
				continue
			}
		} else if hasAuthCheck {
			if authorized, aerr := acs.IsCredentialAuthorizedOnTarget(ctx, t.ServerID, t.InboundTag, t.CredentialEmail, now); aerr == nil && authorized {
				markSuperseded(t, "superseded_by_reauth")
				continue
			}
		}
		k := groupKey{serverID: t.ServerID, email: t.CredentialEmail}
		if _, exists := grouped[k]; !exists {
			order = append(order, k)
		}
		grouped[k] = append(grouped[k], t)
	}
	var firstErr error
	for _, k := range order {
		gTasks := grouped[k]
		targets := make([]InboundTarget, 0, len(gTasks))
		for _, t := range gTasks {
			targets = append(targets, InboundTarget{
				ServerID:   t.ServerID,
				InboundID:  t.InboundID,
				InboundTag: t.InboundTag,
				Protocol:   t.Protocol,
			})
		}
		if derr := s.dispatchAndRecordRevocations(ctx, k.email, targets, gTasks, now); derr != nil && firstErr == nil {
			firstErr = derr
		}
	}
	return firstErr
}

// GetUserPackageForwardPolicy returns the package's forward multiplier and whether landing hops are billed.
func (s *Service) GetUserPackageForwardPolicy(ctx context.Context, userPackageID int64) (float64, bool, error) {
	if userPackageID <= 0 {
		return 1.0, false, nil
	}
	up, err := s.store.GetUserPackage(ctx, userPackageID)
	if err != nil {
		return 1.0, false, err
	}
	pkg, err := s.store.GetPackage(ctx, up.PackageID)
	if err != nil {
		return 1.0, false, err
	}
	mult := pkg.ForwardMultiplier
	if mult <= 0 {
		mult = 1.0
	}
	return mult, pkg.BillLandingNodes, nil
}

// DeductForwardUsage accounts forward traffic through the unified billing state machine
// so quota exhaustion triggers fallback package downgrade or hard revocation identically to Xray traffic.
func (s *Service) DeductForwardUsage(ctx context.Context, userPackageID, upBytes, downBytes, billedBytes int64) (bool, bool, bool, string, error) {
	return s.DeductForwardUsageForPackage(ctx, userPackageID, 0, upBytes, downBytes, billedBytes)
}

// DeductForwardUsageForPackage accounts forward traffic with an optional expectedPackageID CAS guard.
// When expectedPackageID > 0 and the user_package has transitioned to a different package template
// (e.g. degraded to a fallback package), the stale tail delta is skipped so it never exhausts the new package.
func (s *Service) DeductForwardUsageForPackage(ctx context.Context, userPackageID, expectedPackageID, upBytes, downBytes, billedBytes int64) (bool, bool, bool, string, error) {
	if userPackageID <= 0 {
		return false, false, false, "", nil
	}
	now := s.now()
	type casUsageStore interface {
		AddUserPackageUsageIfPackage(ctx context.Context, id, expectedPackageID, upDelta, downDelta, billedDelta int64, now time.Time) (UserPackage, bool, error)
	}
	var (
		updated UserPackage
		applied = true
		err     error
	)
	if cs, ok := s.store.(casUsageStore); ok {
		updated, applied, err = cs.AddUserPackageUsageIfPackage(ctx, userPackageID, expectedPackageID, upBytes, downBytes, billedBytes, now)
	} else {
		updated, err = s.store.AddUserPackageUsage(ctx, userPackageID, upBytes, downBytes, billedBytes, now)
	}
	if err != nil {
		return false, false, false, "", err
	}
	if !applied {
		return false, false, false, "stale_package_generation", nil
	}
	pkgCache := make(map[int64]Package)
	act, enfErr := s.enforceOne(ctx, updated, now, pkgCache)
	if enfErr != nil {
		return false, false, false, "", enfErr
	}

	if act != nil {
		// P0-08: Strict 3-way outcome distinction: DB transition error must NOT report exhausted.
		if !act.Transitioned && act.Error != "" {
			return false, false, false, "", errors.New(act.Error)
		}
		switch act.Action {
		case "degraded":
			fbPkg, fbErr := s.store.GetPackage(ctx, act.ToPackageID)
			if fbErr == nil && !fbPkg.AllowSelfForward {
				return true, false, true, "degraded_no_self_forward", nil
			}
			return false, false, true, "degraded", nil
		case StatusExhausted:
			return true, false, false, "quota_exhausted", nil
		case StatusExpired:
			return false, true, false, "package_expired", nil
		}
	}
	// If enforcement did not trigger a transition (e.g. concurrent top-up cleared the trigger),
	// return clean non-exhausted state rather than trusting a stale snapshot.
	switch updated.Status {
	case StatusExpired:
		return false, true, false, "package_expired", nil
	case StatusExhausted:
		return true, false, false, "quota_exhausted", nil
	case StatusDisabled:
		return true, false, false, "package_disabled", nil
	}
	return false, false, false, "", nil
}

// ApplyStatsReport ingests traffic increments for user packages using batched lookups and a single
// SQLite transaction, computes immutable SettledUserDelta entries, honors BillLandingNodes for
// lite_landing servers, and immediately enforces expiry/exhaustion revocation or fallback downgrade.
func (s *Service) ApplyStatsReport(ctx context.Context, report StatsReport) (*ApplyResult, error) {
	start := time.Now()
	s.reportsProcessed.Add(1)
	defer func() {
		s.totalDurationNs.Add(time.Since(start).Nanoseconds())
	}()

	result := &ApplyResult{
		SettledDeltas: make([]SettledUserDelta, len(report.UserDeltas)),
	}
	if len(report.UserDeltas) == 0 {
		return result, nil
	}

	now := s.now()
	isLiteLanding := strings.EqualFold(strings.TrimSpace(report.ServerRole), "lite_landing")

	// 1. Collect distinct emails.
	emailSet := make(map[string]struct{}, len(report.UserDeltas))
	emails := make([]string, 0, len(report.UserDeltas))
	for _, delta := range report.UserDeltas {
		email := strings.TrimSpace(delta.Email)
		if email == "" {
			continue
		}
		if _, seen := emailSet[email]; !seen {
			emailSet[email] = struct{}{}
			emails = append(emails, email)
		}
	}

	// 2. Batch lookup user packages by email.
	upByEmail := make(map[string]UserPackage, len(emails))
	type batchLookupStore interface {
		LookupUserPackagesByEmails(ctx context.Context, emails []string) (map[string]UserPackage, error)
		LookupPackagesByIDs(ctx context.Context, ids []int64) (map[int64]Package, error)
		LookupNodeMultipliersBatch(ctx context.Context, serverID int64, pairs []PkgInboundKey) (map[PkgInboundKey]MultiplierInfo, error)
	}
	if bls, ok := s.store.(batchLookupStore); ok {
		loaded, err := bls.LookupUserPackagesByEmails(ctx, emails)
		if err != nil {
			s.batchErrors.Add(1)
			return result, err
		}
		upByEmail = loaded
	} else {
		for _, email := range emails {
			up, err := s.store.GetUserPackageByEmail(ctx, email)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					continue
				}
				s.batchErrors.Add(1)
				return result, err
			}
			upByEmail[email] = up
		}
	}

	// 3. Collect distinct package IDs and (package_id, inbound_tag) keys.
	pkgIDSet := make(map[int64]struct{}, len(upByEmail))
	pkgIDs := make([]int64, 0, len(upByEmail))
	pairSet := make(map[PkgInboundKey]struct{})
	pairs := make([]PkgInboundKey, 0)
	for _, delta := range report.UserDeltas {
		email := strings.TrimSpace(delta.Email)
		up, found := upByEmail[email]
		if !found {
			continue
		}
		if _, seen := pkgIDSet[up.PackageID]; !seen {
			pkgIDSet[up.PackageID] = struct{}{}
			pkgIDs = append(pkgIDs, up.PackageID)
		}
		inbTag := strings.TrimSpace(delta.InboundTag)
		if inbTag != "" {
			key := PkgInboundKey{PackageID: up.PackageID, InboundTag: inbTag}
			if _, seen := pairSet[key]; !seen {
				pairSet[key] = struct{}{}
				pairs = append(pairs, key)
			}
		}
	}

	// 4. Batch lookup packages and multipliers.
	pkgCache := make(map[int64]Package, len(pkgIDs))
	multMap := make(map[PkgInboundKey]MultiplierInfo, len(pairs))
	if bls, ok := s.store.(batchLookupStore); ok {
		loadedPkgs, err := bls.LookupPackagesByIDs(ctx, pkgIDs)
		if err != nil {
			s.batchErrors.Add(1)
			return result, err
		}
		pkgCache = loadedPkgs
		loadedMults, err := bls.LookupNodeMultipliersBatch(ctx, report.ServerID, pairs)
		if err != nil {
			s.batchErrors.Add(1)
			return result, err
		}
		multMap = loadedMults
	} else {
		for _, pid := range pkgIDs {
			pkg, err := s.store.GetPackage(ctx, pid)
			if err != nil {
				s.batchErrors.Add(1)
				return result, err
			}
			pkgCache[pid] = pkg
		}
		for _, key := range pairs {
			ov, def, found, err := s.store.LookupNodeMultiplier(ctx, key.PackageID, report.ServerID, key.InboundTag)
			if err != nil {
				s.batchErrors.Add(1)
				return result, err
			}
			multMap[key] = MultiplierInfo{Override: ov, InboundDefault: def, Found: found}
		}
	}

	// 5. Compute immutable single-pass settlement & aggregate per user_package_id.
	batchOrder := make([]int64, 0, len(upByEmail))
	batchByID := make(map[int64]*UsageBatchItem, len(upByEmail))
	for i, delta := range report.UserDeltas {
		email := strings.TrimSpace(delta.Email)
		inbTag := strings.TrimSpace(delta.InboundTag)
		upBytes := delta.UpBytes
		downBytes := delta.DownBytes
		if upBytes < 0 {
			upBytes = 0
		}
		if downBytes < 0 {
			downBytes = 0
		}
		if email == "" {
			result.SettledDeltas[i] = SettledUserDelta{
				Email: email, InboundTag: inbTag, UpBytes: upBytes, DownBytes: downBytes,
				Multiplier: 1.0, BilledBytes: 0, BilledKnown: true, Unattributed: true,
			}
			continue
		}
		if upBytes == 0 && downBytes == 0 {
			if up, found := upByEmail[email]; found {
				pkg := pkgCache[up.PackageID]
				result.SettledDeltas[i] = SettledUserDelta{
					Username: up.Username, UserPackageID: up.ID, PackageID: up.PackageID,
					Email: email, InboundTag: inbTag, UpBytes: 0, DownBytes: 0,
					Multiplier: 1.0, BillingDirection: pkg.BillingDirection, BilledBytes: 0, BilledKnown: true,
				}
			} else {
				result.SettledDeltas[i] = SettledUserDelta{
					Email: email, InboundTag: inbTag, BilledBytes: 0, BilledKnown: true, Unattributed: true,
				}
			}
			continue
		}

		up, found := upByEmail[email]
		if !found {
			result.SkippedEmails = append(result.SkippedEmails, email)
			result.SettledDeltas[i] = SettledUserDelta{
				Email: email, InboundTag: inbTag, UpBytes: upBytes, DownBytes: downBytes,
				Multiplier: 1.0, BilledBytes: 0, BilledKnown: true, Unattributed: true,
			}
			continue
		}
		pkg, ok := pkgCache[up.PackageID]
		if !ok {
			s.batchErrors.Add(1)
			return result, ErrNotFound
		}

		multiplier := 1.0
		unattributed := false
		if inbTag != "" {
			if info, exists := multMap[PkgInboundKey{PackageID: up.PackageID, InboundTag: inbTag}]; exists && info.Found {
				multiplier = ResolveMultiplier(info.Override, info.InboundDefault)
			}
		} else {
			unattributed = true
		}

		if isLiteLanding && !pkg.BillLandingNodes {
			result.SkippedLandingUsers++
			result.SettledDeltas[i] = SettledUserDelta{
				Username: up.Username, UserPackageID: up.ID, PackageID: up.PackageID,
				Email: email, InboundTag: inbTag, UpBytes: upBytes, DownBytes: downBytes,
				Multiplier: multiplier, BillingDirection: pkg.BillingDirection,
				BilledBytes: 0, BilledKnown: true, Unattributed: unattributed,
			}
			continue
		}

		billed := CalculateBilledBytes(pkg.BillingDirection, upBytes, downBytes, multiplier)
		result.SettledDeltas[i] = SettledUserDelta{
			Username: up.Username, UserPackageID: up.ID, PackageID: up.PackageID,
			Email: email, InboundTag: inbTag, UpBytes: upBytes, DownBytes: downBytes,
			Multiplier: multiplier, BillingDirection: pkg.BillingDirection,
			BilledBytes: billed, BilledKnown: true, Unattributed: unattributed,
		}
		item, exists := batchByID[up.ID]
		if !exists {
			item = &UsageBatchItem{UserPackageID: up.ID}
			batchByID[up.ID] = item
			batchOrder = append(batchOrder, up.ID)
		}
		item.UpDelta += upBytes
		item.DownDelta += downBytes
		item.BilledDelta += billed
		result.ProcessedUsers++
		result.TotalBilled += billed
	}

	// 6. Commit all increments in ONE single SQLite transaction.
	if len(batchOrder) > 0 {
		items := make([]UsageBatchItem, 0, len(batchOrder))
		for _, id := range batchOrder {
			items = append(items, *batchByID[id])
		}
		var touchedSnapshots []UserPackage
		type usageBatchStore interface {
			ApplyUsageBatch(ctx context.Context, batch ReportUsageBatch) ([]UserPackage, error)
		}
		if ubs, ok := s.store.(usageBatchStore); ok {
			var err error
			touchedSnapshots, err = ubs.ApplyUsageBatch(ctx, ReportUsageBatch{Items: items, Now: now})
			if err != nil {
				s.batchErrors.Add(1)
				return result, err
			}
		} else {
			touchedSnapshots = make([]UserPackage, 0, len(items))
			for _, item := range items {
				up, err := s.store.AddUserPackageUsage(ctx, item.UserPackageID, item.UpDelta, item.DownDelta, item.BilledDelta, now)
				if err != nil {
					s.batchErrors.Add(1)
					return result, err
				}
				touchedSnapshots = append(touchedSnapshots, up)
			}
		}
		s.batchesCommitted.Add(1)

		enforceReport := &EnforceReport{}
		for _, up := range touchedSnapshots {
			enforceReport.CheckedCount++
			act, enfErr := s.enforceOne(ctx, up, now, pkgCache)
			if act != nil {
				tallyEnforceAction(enforceReport, *act)
			}
			if enfErr != nil {
				return result, enfErr
			}
		}
		result.EnforceReport = enforceReport
	}
	return result, nil
}

// ScanAndEnforce executes due cycle resets and enforces expiry/exhaustion across all active and degraded instances.
// C3-07 (T-08): No cross-DB mutex is held; all state transitions rely solely on SQLite write serialization and strict SQL WHERE CAS.
func (s *Service) ScanAndEnforce(ctx context.Context) (*EnforceReport, error) {
	now := s.now()
	report := &EnforceReport{}
	pkgCache := make(map[int64]Package)

	dueResets, err := s.store.ListDueResetUserPackages(ctx, now)
	if err != nil {
		return report, err
	}
	type resetCASStore interface {
		ResetUserPackageCycleCAS(ctx context.Context, id int64, nextResetAt *time.Time, now time.Time) (updated UserPackage, transitionedToActive bool, resetApplied bool, err error)
	}
	rcas, hasResetCAS := s.store.(resetCASStore)
	for _, up := range dueResets {
		pkg, ok := pkgCache[up.PackageID]
		if !ok {
			pkg, err = s.store.GetPackage(ctx, up.PackageID)
			if err != nil {
				continue
			}
			pkgCache[up.PackageID] = pkg
		}
		nextReset := NextCycleResetAt(now, pkg.ResetMode, pkg.ResetDay)
		var (
			updated              UserPackage
			transitionedToActive bool
			resetApplied         bool
		)
		if hasResetCAS {
			updated, transitionedToActive, resetApplied, err = rcas.ResetUserPackageCycleCAS(ctx, up.ID, nextReset, now)
			if err != nil || !resetApplied {
				continue
			}
		} else {
			notExpired := up.ExpiresAt == nil || up.ExpiresAt.After(now)
			restoreActive := up.Status == StatusExhausted && notExpired
			updated, err = s.store.ResetUserPackageCycle(ctx, up.ID, nextReset, restoreActive, now)
			if err != nil {
				continue
			}
			transitionedToActive = up.Status == StatusExhausted && updated.Status == StatusActive
		}
		act := EnforceAction{
			UserPackageID:   updated.ID,
			Username:        updated.Username,
			CredentialEmail: updated.CredentialEmail,
			Action:          "reset",
			Transitioned:    transitionedToActive,
		}
		if transitionedToActive {
			targets, _ := s.store.GetInboundTargets(ctx, updated.PackageID)
			if allApplied, err := s.syncUpsertCredentialsDetailed(ctx, updated, updated.PackageID); allApplied && err == nil {
				_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, true)
				act.UpsertedCount = len(targets)
			} else if err != nil {
				act.Error = err.Error()
			}
			if s.rateLimitHook != nil {
				_ = s.rateLimitHook.OnUserPackageChanged(ctx, updated.ID)
			}
		}
		tallyEnforceAction(report, act)
	}

	instances, err := s.store.ListEnforceableUserPackages(ctx)
	if err != nil {
		return report, err
	}
	var firstErr error
	for _, up := range instances {
		report.CheckedCount++
		act, enfErr := s.enforceOne(ctx, up, now, pkgCache)
		if act != nil {
			tallyEnforceAction(report, *act)
		}
		if enfErr != nil && firstErr == nil {
			firstErr = enfErr
		}
	}
	// P0-07: Replay any durable pending revocation tombstones for offline/reconnected servers.
	_ = s.ReplayPendingRevocations(ctx, 0)
	return report, firstErr
}

func (s *Service) enforceOne(ctx context.Context, up UserPackage, now time.Time, pkgCache map[int64]Package) (*EnforceAction, error) {
	// Retry credential removal if a previous revoke/disable attempt failed or was queued offline.
	if (up.Status == StatusExpired || up.Status == StatusExhausted || up.Status == StatusDisabled) && !up.CredentialsSynced {
		// P0-01: Never perform synchronous retry RPCs while an outer SQLite tx is open;
		// ScanAndEnforce retries pending revocations outside transactions, and any transition
		// performed earlier in this same tx already registered a post-commit revocation hook.
		if storage.TxFromContext(ctx) != nil {
			return nil, nil
		}
		targets, err := s.store.GetInboundTargets(ctx, up.PackageID)
		if err != nil {
			return &EnforceAction{
				UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
				Action: up.Status, Error: err.Error(),
			}, nil
		}
		pendingTargets := s.filterUnappliedTargets(ctx, up.ID, targets, "remove")
		allApplied, pushErr := s.syncRemoveCredentialsDetailed(ctx, up.ID, up.CredentialEmail, targets, pendingTargets)
		if !allApplied || pushErr != nil {
			msg := "pending server confirmation"
			if pushErr != nil {
				msg = pushErr.Error()
			}
			return &EnforceAction{
				UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
				Action: up.Status, Error: msg,
			}, nil
		}
		_ = s.store.SetUserPackageCredentialsSynced(ctx, up.ID, true)
		return &EnforceAction{
			UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
			Action: up.Status, RemovedCount: len(pendingTargets),
		}, nil
	}

	if up.Status != StatusActive && up.Status != StatusDegraded {
		return nil, nil
	}

	pkg, ok := pkgCache[up.PackageID]
	if !ok {
		var err error
		pkg, err = s.store.GetPackage(ctx, up.PackageID)
		if err != nil {
			return nil, nil
		}
		pkgCache[up.PackageID] = pkg
	}

	var reason string
	if up.ExpiresAt != nil && !up.ExpiresAt.After(now) {
		reason = StatusExpired
	} else {
		effLimit := EffectiveTrafficLimit(up.TrafficLimitBytes, pkg.TrafficLimitBytes)
		if effLimit > 0 && up.TrafficBilled >= effLimit {
			reason = StatusExhausted
		}
	}
	if reason == "" {
		// Converge previously failed/queued credential upserts for active/degraded packages.
		if !up.CredentialsSynced {
			// P0-01: Never perform synchronous retry RPCs while an outer SQLite tx is open.
			if storage.TxFromContext(ctx) != nil {
				return nil, nil
			}
			targets, err := s.store.GetInboundTargets(ctx, up.PackageID)
			if err != nil {
				return &EnforceAction{
					UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
					Action: "upsert_retry", Error: err.Error(),
				}, nil
			}
			pendingTargets := s.filterUnappliedTargets(ctx, up.ID, targets, "upsert")
			allApplied, pushErr := s.syncUpsertTargetsDetailed(ctx, up, targets, pendingTargets)
			if allApplied && pushErr == nil {
				_ = s.store.SetUserPackageCredentialsSynced(ctx, up.ID, true)
				return &EnforceAction{
					UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
					Action: "upsert_retry", UpsertedCount: len(pendingTargets),
				}, nil
			}
			msg := "pending server confirmation"
			if pushErr != nil {
				msg = pushErr.Error()
			}
			return &EnforceAction{
				UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
				Action: "upsert_retry", Error: msg,
			}, nil
		}
		return nil, nil
	}

	inTx := storage.TxFromContext(ctx) != nil
	oldTargets, err := s.store.GetInboundTargets(ctx, up.PackageID)
	if err != nil {
		act := &EnforceAction{
			UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
			Action: reason, Error: err.Error(),
		}
		if inTx {
			return act, err
		}
		return act, nil
	}

	// Fallback package downgrade when configured (and not already degraded onto itself).
	if up.Status == StatusActive && pkg.FallbackPackageID != nil && *pkg.FallbackPackageID > 0 && *pkg.FallbackPackageID != pkg.ID {
		fbPkg, fbErr := s.store.GetPackage(ctx, *pkg.FallbackPackageID)
		if fbErr == nil && fbPkg.Enabled {
			degraded, transitioned, dErr := s.store.DegradeUserPackage(ctx, up.ID, []string{StatusActive}, fbPkg, now)
			if dErr != nil {
				act := &EnforceAction{
					UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
					Action: "degraded", FromPackageID: pkg.ID, ToPackageID: fbPkg.ID, Transitioned: false, Error: dErr.Error(),
				}
				if inTx {
					return act, dErr
				}
				return act, nil
			}
			if !transitioned {
				return nil, nil
			}
			newTargets, ntErr := s.store.GetInboundTargets(ctx, fbPkg.ID)
			if ntErr != nil && inTx {
				return &EnforceAction{
					UserPackageID: degraded.ID, Username: degraded.Username, CredentialEmail: degraded.CredentialEmail,
					Action: "degraded", FromPackageID: pkg.ID, ToPackageID: fbPkg.ID, Transitioned: true, Error: ntErr.Error(),
				}, ntErr
			}
			removeDiff := diffTargets(oldTargets, newTargets)
			// Capture any durable tombstones persisted by DegradeUserPackage for removeDiff.
			var degradeTasks []CredentialRevocationTask
			if rls, ok := s.store.(interface {
				ListPendingRevocations(context.Context, int64) ([]CredentialRevocationTask, error)
			}); ok && len(removeDiff) > 0 {
				allPending, lpErr := rls.ListPendingRevocations(ctx, 0)
				if lpErr != nil && inTx {
					return &EnforceAction{
						UserPackageID: degraded.ID, Username: degraded.Username, CredentialEmail: degraded.CredentialEmail,
						Action: "degraded", FromPackageID: pkg.ID, ToPackageID: fbPkg.ID, Transitioned: true, Error: lpErr.Error(),
					}, lpErr
				}
				if lpErr == nil {
					for _, t := range allPending {
						if t.UserPackageID == degraded.ID && t.CredentialEmail == degraded.CredentialEmail {
							degradeTasks = append(degradeTasks, t)
						}
					}
				}
			}
			if inTx {
				if marker := s.getDirtyMarker(); marker != nil {
					affected := uniqueServerIDs(append(append([]InboundTarget(nil), oldTargets...), newTargets...))
					if len(affected) > 0 {
						if mErr := marker(ctx, affected, "billing_degraded"); mErr != nil {
							return &EnforceAction{
								UserPackageID: degraded.ID, Username: degraded.Username, CredentialEmail: degraded.CredentialEmail,
								Action: "degraded", FromPackageID: pkg.ID, ToPackageID: fbPkg.ID, Transitioned: true, Error: mErr.Error(),
							}, mErr
						}
					}
				}
			}
			runSideEffects := func(sideCtx context.Context) string {
				var pushErr error
				allApplied := true
				if len(removeDiff) > 0 {
					ok, err := s.syncRemoveCredentialsDetailed(sideCtx, degraded.ID, degraded.CredentialEmail, removeDiff, removeDiff)
					if !ok {
						allApplied = false
					}
					pushErr = err
					if s.pusher != nil && len(degradeTasks) > 0 {
						s.updateDegradeTaskOutcomes(sideCtx, degraded.ID, degraded.CredentialEmail, degradeTasks, err, ok, now)
					}
				}
				if len(newTargets) > 0 {
					ok, err := s.syncUpsertTargetsDetailed(sideCtx, degraded, newTargets, newTargets)
					if !ok {
						allApplied = false
					}
					if err != nil && pushErr == nil {
						pushErr = err
					}
				}
				if allApplied && pushErr == nil {
					_ = s.store.SetUserPackageCredentialsSynced(sideCtx, degraded.ID, true)
				}
				if s.rateLimitHook != nil {
					_ = s.rateLimitHook.OnUserPackageChanged(sideCtx, degraded.ID)
				}
				if pushErr != nil {
					return pushErr.Error()
				}
				return ""
			}
			var pushErrMsg string
			// P0-01: Never perform synchronous network RPC pushes while an outer SQLite tx is open.
			if inTx {
				postCtx := storage.WithoutTx(ctx)
				hookFn := func() {
					if disp := s.getPostCommitDispatcher(); disp != nil {
						disp(func() { _ = runSideEffects(postCtx) })
					} else {
						_ = runSideEffects(postCtx)
					}
				}
				if !storage.OnTxCommit(ctx, hookFn) {
					pushErrMsg = runSideEffects(postCtx)
				}
			} else {
				pushErrMsg = runSideEffects(ctx)
			}
			return &EnforceAction{
				UserPackageID:   degraded.ID,
				Username:        degraded.Username,
				CredentialEmail: degraded.CredentialEmail,
				Action:          "degraded",
				FromPackageID:   pkg.ID,
				ToPackageID:     fbPkg.ID,
				RemovedCount:    len(removeDiff),
				UpsertedCount:   len(newTargets),
				Transitioned:    true,
				PushError:       pushErrMsg,
				Error:           pushErrMsg,
			}, nil
		}
	}

	// Hard revoke: atomically mark expired/exhausted (CAS-guarded in SQL) and remove user credentials from all associated servers.
	transitioned, err := s.store.TransitionStatus(ctx, up.ID, []string{StatusActive, StatusDegraded}, reason, false, now)
	if err != nil {
		act := &EnforceAction{
			UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
			Action: reason, Transitioned: false, Error: err.Error(),
		}
		if inTx {
			return act, err
		}
		return act, nil
	}
	if !transitioned {
		return nil, nil
	}
	// Persist durable pending revocation tombstones inside the active transaction as well (P0-07).
	// R4-03: Never swallow EnqueueRevocationTasks errors; abort immediately so the enclosing tx rolls back.
	var revokeTasks []CredentialRevocationTask
	if enq, ok := s.store.(interface {
		EnqueueRevocationTasks(context.Context, []CredentialRevocationTask, time.Time) ([]CredentialRevocationTask, error)
	}); ok && len(oldTargets) > 0 {
		toEnqueue := make([]CredentialRevocationTask, 0, len(oldTargets))
		for _, t := range oldTargets {
			toEnqueue = append(toEnqueue, CredentialRevocationTask{
				UserPackageID:   up.ID,
				Username:        up.Username,
				ServerID:        t.ServerID,
				InboundID:       t.InboundID,
				InboundTag:      t.InboundTag,
				Protocol:        t.Protocol,
				CredentialEmail: up.CredentialEmail,
				Status:          RevocationPending,
			})
		}
		revokeTasks, err = enq.EnqueueRevocationTasks(ctx, toEnqueue, now)
		if err != nil {
			return &EnforceAction{
				UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
				Action: reason, Transitioned: false, Error: err.Error(),
			}, err
		}
	}
	if inTx {
		if marker := s.getDirtyMarker(); marker != nil {
			affected := uniqueServerIDs(oldTargets)
			if len(affected) > 0 {
				if mErr := marker(ctx, affected, "billing_"+reason); mErr != nil {
					return &EnforceAction{
						UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
						Action: reason, Transitioned: true, Error: mErr.Error(),
					}, mErr
				}
			}
		}
	}
	runRevokeEffects := func(sideCtx context.Context) string {
		allApplied, pushErr := s.syncRemoveCredentialsDetailed(sideCtx, up.ID, up.CredentialEmail, oldTargets, oldTargets)
		if len(revokeTasks) > 0 {
			s.updateDegradeTaskOutcomes(sideCtx, up.ID, up.CredentialEmail, revokeTasks, pushErr, allApplied, now)
		}
		if allApplied && pushErr == nil {
			_ = s.store.SetUserPackageCredentialsSynced(sideCtx, up.ID, true)
		}
		if s.rateLimitHook != nil {
			_ = s.rateLimitHook.OnUserPackageRemoved(sideCtx, up.CredentialEmail, uniqueServerIDs(oldTargets))
		}
		if pushErr != nil {
			return pushErr.Error()
		}
		return ""
	}
	var pushErrMsg string
	if inTx {
		postCtx := storage.WithoutTx(ctx)
		hookFn := func() {
			if disp := s.getPostCommitDispatcher(); disp != nil {
				disp(func() { _ = runRevokeEffects(postCtx) })
			} else {
				_ = runRevokeEffects(postCtx)
			}
		}
		if !storage.OnTxCommit(ctx, hookFn) {
			pushErrMsg = runRevokeEffects(postCtx)
		}
	} else {
		pushErrMsg = runRevokeEffects(ctx)
	}
	return &EnforceAction{
		UserPackageID:   up.ID,
		Username:        up.Username,
		CredentialEmail: up.CredentialEmail,
		Action:          reason,
		FromPackageID:   pkg.ID,
		RemovedCount:    len(oldTargets),
		Transitioned:    true,
		PushError:       pushErrMsg,
		Error:           pushErrMsg,
	}, nil
}

func (s *Service) updateDegradeTaskOutcomes(ctx context.Context, upID int64, _ string, tasks []CredentialRevocationTask, pushErr error, allApplied bool, now time.Time) {
	tdos, hasDispatchStore := s.store.(interface {
		UpdateRevocationTaskDispatchOutcome(context.Context, int64, string, int64, string, int64, string, time.Time) error
	})
	tos, hasTaskStore := s.store.(interface {
		UpdateRevocationTaskOutcome(context.Context, int64, string, int64, string, time.Time) error
	})
	if !hasDispatchStore && !hasTaskStore {
		return
	}
	record := func(id int64, status string, reqVer int64, opID string, dispVer int64, msg string) {
		if hasDispatchStore {
			_ = tdos.UpdateRevocationTaskDispatchOutcome(ctx, id, status, reqVer, opID, dispVer, msg, now)
			return
		}
		_ = tos.UpdateRevocationTaskOutcome(ctx, id, status, reqVer, msg, now)
	}
	syncBySrv := make(map[int64]UserPackageServerSync)
	if ls, ok := s.store.(interface {
		ListUserPackageServerSyncs(context.Context, int64) ([]UserPackageServerSync, error)
	}); ok {
		if rows, err := ls.ListUserPackageServerSyncs(ctx, upID); err == nil {
			for _, r := range rows {
				if r.Action == "remove" {
					syncBySrv[r.ServerID] = r
				}
			}
		}
	}
	for _, task := range tasks {
		if sr, ok := syncBySrv[task.ServerID]; ok {
			switch sr.State {
			case SyncStateApplied:
				record(task.ID, RevocationApplied, sr.RequiredVersion, sr.DispatchedOpID, sr.DispatchedVersion, "")
			case SyncStateDispatched:
				record(task.ID, RevocationDispatched, sr.RequiredVersion, sr.DispatchedOpID, sr.DispatchedVersion, sr.LastError)
			default:
				record(task.ID, RevocationFailed, sr.RequiredVersion, sr.DispatchedOpID, sr.DispatchedVersion, sr.LastError)
			}
			continue
		}
		if allApplied && pushErr == nil {
			record(task.ID, RevocationApplied, task.RequiredVersion, "", 0, "")
		} else {
			msg := ""
			if pushErr != nil {
				msg = pushErr.Error()
			}
			record(task.ID, RevocationFailed, task.RequiredVersion, "", 0, msg)
		}
	}
}

func tallyEnforceAction(r *EnforceReport, a EnforceAction) {
	r.Actions = append(r.Actions, a)
	switch a.Action {
	case "reset":
		r.ResetCount++
	case StatusExpired:
		r.ExpiredCount++
	case StatusExhausted:
		r.ExhaustCount++
	case "degraded":
		r.DegradeCount++
	}
}

// RunScheduler runs ScanAndEnforce periodically until ctx is cancelled.
func (s *Service) RunScheduler(ctx context.Context) {
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = s.ScanAndEnforce(ctx)
		}
	}
}

// StartScheduler starts periodic package enforcement in a background goroutine until ctx is cancelled.
func (s *Service) StartScheduler(ctx context.Context) {
	go s.RunScheduler(ctx)
}

// BuildUserPackageSubscriptionNodes generates subscription nodes customized for a specific UserPackage
// with its unique credential_uuid, credential_secret, credential_email, custom_name, sort_order, and multiplier.
// Returns an empty slice if the instance is expired, exhausted, or disabled.
func (s *Service) BuildUserPackageSubscriptionNodes(ctx context.Context, userPkgID int64) ([]SubscriptionNode, error) {
	bundle, err := s.BuildUserPackageSubscriptionBundle(ctx, userPkgID)
	if err != nil {
		return nil, err
	}
	return bundle.Nodes, nil
}

// BuildUserPackageSubscriptionBundle builds subscription nodes along with status/notice metadata.
func (s *Service) BuildUserPackageSubscriptionBundle(ctx context.Context, userPkgID int64) (*SubscriptionBundle, error) {
	up, err := s.store.GetUserPackage(ctx, userPkgID)
	if err != nil {
		return nil, err
	}
	pkg, err := s.store.GetPackage(ctx, up.PackageID)
	if err != nil {
		return nil, err
	}

	now := s.now()
	effLimit := EffectiveTrafficLimit(up.TrafficLimitBytes, pkg.TrafficLimitBytes)
	switch {
	case !pkg.Enabled || up.Status == StatusDisabled:
		return &SubscriptionBundle{UserPackageID: up.ID, Status: StatusDisabled, Notice: "package disabled", Nodes: []SubscriptionNode{}}, nil
	case up.Status == StatusExpired || (up.ExpiresAt != nil && !up.ExpiresAt.After(now)):
		return &SubscriptionBundle{UserPackageID: up.ID, Status: StatusExpired, Notice: "package expired", Nodes: []SubscriptionNode{}}, nil
	case up.Status == StatusExhausted || (effLimit > 0 && up.TrafficBilled >= effLimit):
		return &SubscriptionBundle{UserPackageID: up.ID, Status: StatusExhausted, Notice: "traffic exhausted", Nodes: []SubscriptionNode{}}, nil
	}

	infos, err := s.store.ListPackageNodes(ctx, up.PackageID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(infos, func(i, j int) bool {
		if infos[i].SortOrder != infos[j].SortOrder {
			return infos[i].SortOrder < infos[j].SortOrder
		}
		return infos[i].InboundID < infos[j].InboundID
	})

	nodes := make([]SubscriptionNode, 0, len(infos))
	for _, info := range infos {
		if !info.SettingEnabled || !info.InboundEnabled {
			continue
		}
		name := strings.TrimSpace(info.CustomName)
		if name == "" {
			name = strings.TrimSpace(info.InboundRemark)
		}
		if name == "" {
			name = info.InboundTag
		}
		mult := ResolveMultiplier(info.MultiplierOverride, info.TrafficMultiplier)
		clientCfg := buildClientConfig(info, name, up)
		nodes = append(nodes, SubscriptionNode{
			UserPackageID:    up.ID,
			PackageID:        up.PackageID,
			ServerID:         info.ServerID,
			ServerName:       info.ServerName,
			ServerHost:       info.ServerHost,
			InboundID:        info.InboundID,
			InboundTag:       info.InboundTag,
			Name:             name,
			SortOrder:        info.SortOrder,
			Protocol:         info.Protocol,
			Transport:        info.Transport,
			Security:         info.Security,
			Port:             info.Port,
			PortRange:        info.PortRange,
			Multiplier:       mult,
			CredentialEmail:  up.CredentialEmail,
			CredentialUUID:   up.CredentialUUID,
			CredentialSecret: up.CredentialSecret,
			ClientConfig:     clientCfg,
		})
	}
	return &SubscriptionBundle{
		UserPackageID: up.ID,
		Status:        up.Status,
		Nodes:         nodes,
	}, nil
}

func buildClientConfig(info InboundNodeInfo, name string, up UserPackage) map[string]any {
	cfg := map[string]any{
		"name":             name,
		"type":             strings.ToLower(info.Protocol),
		"server":           info.ServerHost,
		"port":             info.Port,
		"network":          info.Transport,
		"security":         info.Security,
		"credential_email": up.CredentialEmail,
	}
	switch strings.ToLower(info.Protocol) {
	case "vless", "vmess":
		cfg["uuid"] = up.CredentialUUID
	case "trojan", "anytls", "hysteria", "hysteria2":
		cfg["password"] = up.CredentialSecret
	case "shadowsocks", "ss":
		cfg["password"] = up.CredentialSecret
	case "snell":
		cfg["psk"] = up.CredentialSecret
	case "mieru", "naive", "ssh", "socks", "http":
		cfg["username"] = up.CredentialEmail
		cfg["password"] = up.CredentialSecret
	case "wireguard":
		cfg["private_key"] = up.CredentialSecret
	default:
		cfg["uuid"] = up.CredentialUUID
		cfg["password"] = up.CredentialSecret
	}
	if strings.TrimSpace(info.StreamJSON) != "" && info.StreamJSON != "{}" {
		var stream map[string]any
		if json.Unmarshal([]byte(info.StreamJSON), &stream) == nil && len(stream) > 0 {
			cfg["stream"] = stream
		}
	}
	return cfg
}

// GenerateRedeemCodes creates a single or batch of redeem codes.
func (s *Service) GenerateRedeemCodes(ctx context.Context, req GenerateRedeemCodesRequest) ([]RedeemCode, error) {
	purpose := strings.ToLower(strings.TrimSpace(req.Purpose))
	switch purpose {
	case RedeemPurposeRegister, RedeemPurposeRenew, RedeemPurposeBindPackage:
	default:
		return nil, fmt.Errorf("%w: invalid redeem code purpose %q", ErrInvalidInput, req.Purpose)
	}
	if purpose == RedeemPurposeBindPackage && (req.PackageID == nil || *req.PackageID <= 0) {
		return nil, fmt.Errorf("%w: package_id is required for bind_package redeem codes", ErrInvalidInput)
	}
	if req.PackageID != nil && *req.PackageID > 0 {
		if _, err := s.store.GetPackage(ctx, *req.PackageID); err != nil {
			return nil, fmt.Errorf("%w: package %d not found", ErrInvalidInput, *req.PackageID)
		}
	}
	count := req.Count
	if count <= 0 {
		count = 1
	}
	if count > 500 {
		return nil, fmt.Errorf("%w: batch count cannot exceed 500", ErrInvalidInput)
	}
	maxUses := req.MaxUses
	if maxUses <= 0 {
		maxUses = 1
	}
	if req.DurationDays < 0 || req.TrafficBytes < 0 {
		return nil, fmt.Errorf("%w: duration_days and traffic_bytes must be >= 0", ErrInvalidInput)
	}

	codes := make([]RedeemCode, 0, count)
	seen := make(map[string]struct{}, count)
	for i := 0; i < count; i++ {
		var codeStr string
		if count == 1 && strings.TrimSpace(req.Code) != "" {
			codeStr = strings.ToUpper(strings.TrimSpace(req.Code))
		} else {
			var err error
			for tries := 0; tries < 10; tries++ {
				codeStr, err = generateCodeString(req.Prefix, 12)
				if err != nil {
					return nil, err
				}
				if _, dup := seen[codeStr]; !dup {
					break
				}
			}
		}
		seen[codeStr] = struct{}{}
		var exp *time.Time
		if req.ExpiresAt != nil && !req.ExpiresAt.IsZero() {
			t := req.ExpiresAt.UTC()
			exp = &t
		}
		codes = append(codes, RedeemCode{
			Code:         codeStr,
			Purpose:      purpose,
			PackageID:    req.PackageID,
			DurationDays: req.DurationDays,
			TrafficBytes: req.TrafficBytes,
			MaxUses:      maxUses,
			BatchTag:     strings.TrimSpace(req.BatchTag),
			ExpiresAt:    exp,
			CreatedBy:    strings.TrimSpace(req.CreatedBy),
			Enabled:      true,
		})
	}
	return s.store.CreateRedeemCodes(ctx, codes)
}

// ListRedeemCodes lists redeem codes filtered optionally by batch_tag.
func (s *Service) ListRedeemCodes(ctx context.Context, batchTag string, limit, offset int) ([]RedeemCode, int, error) {
	return s.store.ListRedeemCodes(ctx, batchTag, limit, offset)
}

// SetRedeemCodeEnabled toggles whether a redeem code can be redeemed.
func (s *Service) SetRedeemCodeEnabled(ctx context.Context, id int64, enabled bool) error {
	return s.store.SetRedeemCodeEnabled(ctx, id, enabled)
}

// DeleteRedeemCode removes a redeem code.
func (s *Service) DeleteRedeemCode(ctx context.Context, id int64) error {
	return s.store.DeleteRedeemCode(ctx, id)
}

// RedeemCode atomically validates and redeems a code for username.
// For renew/bind_package, credential sync and rate limit hooks run immediately after commit.
func (s *Service) RedeemCode(ctx context.Context, req RedeemRequest) (*RedeemResult, error) {
	normalized := strings.ToUpper(strings.TrimSpace(req.Code))
	username := strings.TrimSpace(req.Username)
	if normalized == "" {
		return nil, fmt.Errorf("%w: code is required", ErrInvalidInput)
	}
	if username == "" {
		return nil, fmt.Errorf("%w: username is required", ErrInvalidInput)
	}

	now := s.now()
	var needSync bool
	code, up, err := s.store.RedeemCodeAtomic(ctx, normalized, username, now, func(tx RedeemTx, c RedeemCode, _ *RedeemUseRecord) (*UserPackage, error) {
		switch c.Purpose {
		case RedeemPurposeRegister:
			return nil, nil
		case RedeemPurposeRenew:
			if req.UserPackageID <= 0 {
				return nil, fmt.Errorf("%w: user_package_id is required to renew", ErrInvalidInput)
			}
			target, err := tx.GetUserPackage(ctx, req.UserPackageID)
			if err != nil {
				return nil, err
			}
			// Strict IDOR check inside transaction so unauthorized attempt never consumes the code.
			if target.Username != username {
				return nil, ErrForbidden
			}
			pkg, err := tx.GetPackage(ctx, target.PackageID)
			if err != nil {
				return nil, err
			}
			applyRenewFields(&target, pkg, c.DurationDays, c.TrafficBytes, false, now)
			updated, err := tx.UpdateUserPackage(ctx, target)
			if err != nil {
				return nil, err
			}
			needSync = updated.Status == StatusActive
			return &updated, nil
		case RedeemPurposeBindPackage:
			if c.PackageID == nil || *c.PackageID <= 0 {
				return nil, fmt.Errorf("%w: redeem code has no package_id", ErrInvalidInput)
			}
			pkg, err := tx.GetPackage(ctx, *c.PackageID)
			if err != nil {
				return nil, err
			}
			if !pkg.Enabled {
				return nil, ErrPackageDisabled
			}
			secret, err := generateSecret(18)
			if err != nil {
				return nil, err
			}
			days := pkg.DurationDays
			if c.DurationDays > 0 {
				days = c.DurationDays
			}
			var expPtr *time.Time
			if days > 0 {
				t := now.Add(time.Duration(days) * 24 * time.Hour)
				expPtr = &t
			}
			trafficLimit := c.TrafficBytes
			if trafficLimit <= 0 {
				trafficLimit = 0
			}
			created, err := tx.CreateUserPackage(ctx, UserPackage{
				Username:          username,
				PackageID:         pkg.ID,
				Label:             strings.TrimSpace(req.Label),
				CredentialUUID:    uuid.NewString(),
				CredentialSecret:  secret,
				Status:            StatusActive,
				TrafficLimitBytes: trafficLimit,
				SpeedOverrideMbps: -1,
				DeviceOverride:    -1,
				OnlineIPOverride:  -1,
				StartedAt:         now,
				ExpiresAt:         expPtr,
				CycleResetAt:      NextCycleResetAt(now, pkg.ResetMode, pkg.ResetDay),
				CredentialsSynced: false,
			})
			if err != nil {
				return nil, err
			}
			needSync = true
			return &created, nil
		default:
			return nil, fmt.Errorf("%w: unsupported redeem purpose %q", ErrInvalidInput, c.Purpose)
		}
	})
	if err != nil {
		return nil, err
	}

	if needSync && up != nil {
		if allApplied, _ := s.syncUpsertCredentialsDetailed(ctx, *up, up.PackageID); allApplied {
			up.CredentialsSynced = true
			_ = s.store.SetUserPackageCredentialsSynced(ctx, up.ID, true)
		}
		if s.rateLimitHook != nil {
			_ = s.rateLimitHook.OnUserPackageChanged(ctx, up.ID)
		}
	}
	return &RedeemResult{
		Code:        code.Code,
		Purpose:     code.Purpose,
		PackageID:   code.PackageID,
		UserPackage: up,
	}, nil
}

func (s *Service) filterUnappliedTargets(ctx context.Context, userPackageID int64, allTargets []InboundTarget, action string) []InboundTarget {
	type syncListStore interface {
		ListUserPackageServerSyncs(ctx context.Context, userPackageID int64) ([]UserPackageServerSync, error)
	}
	ls, ok := s.store.(syncListStore)
	if !ok || len(allTargets) == 0 {
		return allTargets
	}
	rows, err := ls.ListUserPackageServerSyncs(ctx, userPackageID)
	if err != nil || len(rows) == 0 {
		return allTargets
	}
	applied := make(map[int64]bool, len(rows))
	for _, r := range rows {
		if r.Action == action && r.State == SyncStateApplied {
			applied[r.ServerID] = true
		}
	}
	if len(applied) == 0 {
		return allTargets
	}
	pending := make([]InboundTarget, 0, len(allTargets))
	for _, t := range allTargets {
		if !applied[t.ServerID] {
			pending = append(pending, t)
		}
	}
	return pending
}

func (s *Service) recordConfirmedOutcomes(ctx context.Context, userPackageID int64, action string, allTargets, attemptedTargets []InboundTarget, outcomes map[int64]SyncServerOutcome, callErr error) bool {
	validSrvIDs := uniqueServerIDs(allTargets)
	attemptedSrvs := uniqueServerIDs(attemptedTargets)
	updates := make([]UserPackageServerSync, 0, len(attemptedSrvs))
	allAttemptedApplied := callErr == nil
	for _, sid := range attemptedSrvs {
		oc, hasOutcome := outcomes[sid]
		opID := strings.TrimSpace(oc.OpID)
		dispVer := int64(0)
		if opID != "" && oc.Version > 0 {
			dispVer = oc.Version
		}
		rec := UserPackageServerSync{
			UserPackageID:     userPackageID,
			ServerID:          sid,
			Action:            action,
			RequiredVersion:   oc.Version,
			DispatchedOpID:    opID,
			DispatchedVersion: dispVer,
		}
		switch {
		case hasOutcome && oc.Applied && oc.Err == nil:
			rec.State = SyncStateApplied
		case hasOutcome && oc.Queued:
			rec.State = SyncStateDispatched
			if oc.Err != nil {
				rec.LastError = oc.Err.Error()
			}
			allAttemptedApplied = false
		default:
			rec.State = SyncStateFailed
			if hasOutcome && oc.Err != nil {
				rec.LastError = oc.Err.Error()
			} else if callErr != nil {
				rec.LastError = callErr.Error()
			}
			allAttemptedApplied = false
		}
		updates = append(updates, rec)
	}
	type syncRecordStore interface {
		RecordUserPackageServerSyncs(ctx context.Context, userPackageID int64, validServerIDs []int64, updates []UserPackageServerSync) (bool, error)
	}
	if rs, ok := s.store.(syncRecordStore); ok {
		allApplied, err := rs.RecordUserPackageServerSyncs(ctx, userPackageID, validSrvIDs, updates)
		if err != nil {
			return false
		}
		return allApplied && callErr == nil
	}
	return allAttemptedApplied
}

func (s *Service) syncRemoveCredentials(ctx context.Context, email string, targets []InboundTarget) error {
	if s.pusher == nil || len(targets) == 0 {
		return nil
	}
	return s.pusher.RemoveUserFromServers(ctx, email, targets)
}

func (s *Service) syncRemoveCredentialsDetailed(ctx context.Context, userPackageID int64, email string, allTargets, pendingTargets []InboundTarget) (bool, error) {
	if s.pusher == nil || len(allTargets) == 0 {
		return true, nil
	}
	if cp, ok := s.pusher.(ConfirmedAgentPusher); ok {
		if len(pendingTargets) == 0 {
			return s.recordConfirmedOutcomes(ctx, userPackageID, "remove", allTargets, nil, nil, nil), nil
		}
		outcomes, err := cp.RemoveUserFromServersConfirmed(ctx, email, pendingTargets)
		allApplied := s.recordConfirmedOutcomes(ctx, userPackageID, "remove", allTargets, pendingTargets, outcomes, err)
		return allApplied, err
	}
	if len(pendingTargets) == 0 {
		return true, nil
	}
	err := s.pusher.RemoveUserFromServers(ctx, email, pendingTargets)
	return err == nil, err
}

func (s *Service) syncUpsertCredentialsDetailed(ctx context.Context, up UserPackage, packageID int64) (bool, error) {
	if s.pusher == nil {
		return true, nil
	}
	targets, err := s.store.GetInboundTargets(ctx, packageID)
	if err != nil || len(targets) == 0 {
		return err == nil, err
	}
	return s.syncUpsertTargetsDetailed(ctx, up, targets, targets)
}

func (s *Service) syncUpsertTargetsDetailed(ctx context.Context, up UserPackage, allTargets, pendingTargets []InboundTarget) (bool, error) {
	if s.pusher == nil || len(allTargets) == 0 {
		return true, nil
	}
	cred := UserCredential{
		UserPackageID:    up.ID,
		Username:         up.Username,
		CredentialEmail:  up.CredentialEmail,
		CredentialUUID:   up.CredentialUUID,
		CredentialSecret: up.CredentialSecret,
	}
	if cp, ok := s.pusher.(ConfirmedAgentPusher); ok {
		if len(pendingTargets) == 0 {
			return s.recordConfirmedOutcomes(ctx, up.ID, "upsert", allTargets, nil, nil, nil), nil
		}
		outcomes, err := cp.UpsertUserOnServersConfirmed(ctx, cred, pendingTargets)
		allApplied := s.recordConfirmedOutcomes(ctx, up.ID, "upsert", allTargets, pendingTargets, outcomes, err)
		return allApplied, err
	}
	if len(pendingTargets) == 0 {
		return true, nil
	}
	err := s.pusher.UpsertUserOnServers(ctx, cred, pendingTargets)
	return err == nil, err
}

func diffTargets(oldTargets, newTargets []InboundTarget) []InboundTarget {
	keep := make(map[string]struct{}, len(newTargets))
	for _, t := range newTargets {
		keep[fmt.Sprintf("%d:%s", t.ServerID, t.InboundTag)] = struct{}{}
	}
	removed := make([]InboundTarget, 0)
	for _, t := range oldTargets {
		if _, ok := keep[fmt.Sprintf("%d:%s", t.ServerID, t.InboundTag)]; !ok {
			removed = append(removed, t)
		}
	}
	return removed
}

func uniqueServerIDs(targets []InboundTarget) []int64 {
	seen := make(map[int64]struct{}, len(targets))
	out := make([]int64, 0, len(targets))
	for _, t := range targets {
		if _, ok := seen[t.ServerID]; !ok {
			seen[t.ServerID] = struct{}{}
			out = append(out, t.ServerID)
		}
	}
	return out
}
