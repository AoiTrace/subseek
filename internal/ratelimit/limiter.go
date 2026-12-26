package ratelimit

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

// MergeEffectiveLimit combines limits using two-level precedence:
//   - Speed: nodeSpeedOverrideMbps (>= 0) > user.SpeedOverrideMbps (>= 0) > pkg.SpeedLimitMbps,
//     then constrained with active SpeedMonitor tempLimit by taking the stricter minimum.
//   - Device/OnlineIP: user override (>= 0) > package default.
func MergeEffectiveLimit(pkg PackageLimitDefaults, user UserLimitOverride, nodeSpeedOverrideMbps float64, temp *ActiveTempLimit, now time.Time) EffectiveLimit {
	var baseSpeed float64
	switch {
	case nodeSpeedOverrideMbps >= 0:
		baseSpeed = nodeSpeedOverrideMbps
	case user.SpeedOverrideMbps >= 0:
		baseSpeed = user.SpeedOverrideMbps
	default:
		baseSpeed = pkg.SpeedLimitMbps
	}
	if baseSpeed < 0 {
		baseSpeed = 0
	}

	effSpeed := baseSpeed
	var (
		tempSpeed     float64
		tempUntilUnix int64
	)
	if temp != nil && temp.LimitMbps > 0 && now.Before(temp.ExpiresAt) {
		if baseSpeed == 0 || temp.LimitMbps < baseSpeed {
			tempSpeed = temp.LimitMbps
			effSpeed = temp.LimitMbps
		} else {
			tempSpeed = baseSpeed
		}
		tempUntilUnix = temp.ExpiresAt.Unix()
	}

	device := pkg.DeviceLimit
	if user.DeviceOverride >= 0 {
		device = user.DeviceOverride
	}
	if device < 0 {
		device = 0
	}

	onlineIP := pkg.OnlineIPLimit
	if user.OnlineIPOverride >= 0 {
		onlineIP = user.OnlineIPOverride
	}
	if onlineIP < 0 {
		onlineIP = 0
	}

	action := strings.TrimSpace(pkg.IPExceedAction)
	if action != IPExceedReject && action != IPExceedKickOldest {
		action = IPExceedReject
	}

	baseBPS := MbpsToBytesPerSec(baseSpeed)
	tempBPS := MbpsToBytesPerSec(tempSpeed)
	return EffectiveLimit{
		CredentialEmail:    user.CredentialEmail,
		SpeedLimitMbps:     effSpeed,
		SpeedLimitBPS:      baseBPS,
		BaseSpeedLimitMbps: baseSpeed,
		BaseSpeedLimitBPS:  baseBPS,
		TempSpeedLimitMbps: tempSpeed,
		TempSpeedLimitBPS:  tempBPS,
		DeviceLimit:        device,
		OnlineIPLimit:      onlineIP,
		IPExceedAction:     action,
		TempUntilUnix:      tempUntilUnix,
	}
}

// resolvePerServerNodeSpeed picks the strictest explicit speed override among inbounds bound on each server.
// If no inbound on a server has a >= 0 override, returns -1 (inherit user/package).
func resolvePerServerNodeSpeed(nodes []ServerNodeLimit) map[int64]float64 {
	byServer := make(map[int64]float64)
	for _, n := range nodes {
		cur, seen := byServer[n.ServerID]
		if !seen {
			byServer[n.ServerID] = n.SpeedOverrideMbps
			continue
		}
		if n.SpeedOverrideMbps < 0 {
			continue
		}
		if cur < 0 {
			byServer[n.ServerID] = n.SpeedOverrideMbps
			continue
		}
		// Both explicit (>= 0): stricter positive limit wins over unlimited (0) or looser positive limit.
		switch {
		case cur == 0:
			byServer[n.ServerID] = n.SpeedOverrideMbps
		case n.SpeedOverrideMbps > 0 && n.SpeedOverrideMbps < cur:
			byServer[n.ServerID] = n.SpeedOverrideMbps
		}
	}
	return byServer
}

// Service coordinates two-level rate-limit merging, WebSocket hot pushes,
// rule CRUD, audit queries, and the SpeedMonitor dynamic auto-limiting state machine.
type Service struct {
	store        RateLimitStore
	pusher       AgentPusher
	nowFn        func() time.Time
	pollInterval time.Duration
	version      atomic.Int64

	// Tracks the last set of server IDs a credential_email was pushed to, for diff removal,
	// and serializes (live-state read -> version allocation -> PushRateLimits) per serverID.
	srvMu              sync.Mutex
	pushedServers      map[string]map[int64]struct{}
	serverPushLocks    map[int64]*sync.Mutex
	dirtyMarker        func(ctx context.Context, serverIDs []int64, reason string) error
	postCommitDispatch func(fn func())

	monitor *speedMonitor
}

// SetDirtyMarker registers an optional transactional hook invoked inside an active SQLite tx
// to persist durable rate-limit dirty markers before commit (R4-03).
func (s *Service) SetDirtyMarker(fn func(ctx context.Context, serverIDs []int64, reason string) error) {
	s.srvMu.Lock()
	s.dirtyMarker = fn
	s.srvMu.Unlock()
}

func (s *Service) getDirtyMarker() func(ctx context.Context, serverIDs []int64, reason string) error {
	s.srvMu.Lock()
	fn := s.dirtyMarker
	s.srvMu.Unlock()
	return fn
}

// SetPostCommitDispatcher registers an optional async dispatcher for post-commit push work
// so tx commit hooks never block on remote network I/O (R4-03).
func (s *Service) SetPostCommitDispatcher(fn func(fn func())) {
	s.srvMu.Lock()
	s.postCommitDispatch = fn
	s.srvMu.Unlock()
}

func (s *Service) getPostCommitDispatcher() func(fn func()) {
	s.srvMu.Lock()
	fn := s.postCommitDispatch
	s.srvMu.Unlock()
	return fn
}

// Option customizes a ratelimit Service.
type Option func(*Service)

// WithClock overrides the clock for deterministic tests.
func WithClock(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
		}
	}
}

// WithPollInterval configures the background expiry patrol interval (default 10s).
func WithPollInterval(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.pollInterval = d
		}
	}
}

// NewService constructs a ratelimit Service.
func NewService(store RateLimitStore, pusher AgentPusher, opts ...Option) *Service {
	s := &Service{
		store:           store,
		pusher:          pusher,
		nowFn:           func() time.Time { return time.Now().UTC() },
		pollInterval:    10 * time.Second,
		pushedServers:   make(map[string]map[int64]struct{}),
		serverPushLocks: make(map[int64]*sync.Mutex),
		monitor:         newSpeedMonitor(),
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

func (s *Service) nextVersionForServer(ctx context.Context, serverID int64) (int64, error) {
	type persistentVersionStore interface {
		NextVersion(ctx context.Context, serverID int64) (int64, error)
	}
	if pvs, ok := s.store.(persistentVersionStore); ok {
		ver, err := pvs.NextVersion(ctx, serverID)
		if err != nil {
			return 0, err
		}
		if ver <= 0 {
			return 0, fmt.Errorf("ratelimit: persistent version store returned non-positive version %d", ver)
		}
		for {
			cur := s.version.Load()
			if ver <= cur || s.version.CompareAndSwap(cur, ver) {
				break
			}
		}
		return ver, nil
	}
	return s.version.Add(1), nil
}

// CurrentVersion returns the persisted rate limit version for serverID without incrementing
// an existing row (lazily initializing unseen servers to 1 on persistent stores).
func (s *Service) CurrentVersion(ctx context.Context, serverID int64) (int64, error) {
	type currentVersionStore interface {
		CurrentVersion(ctx context.Context, serverID int64) (int64, error)
	}
	if cvs, ok := s.store.(currentVersionStore); ok {
		ver, err := cvs.CurrentVersion(ctx, serverID)
		if err != nil {
			return 0, err
		}
		for {
			cur := s.version.Load()
			if ver <= cur || s.version.CompareAndSwap(cur, ver) {
				break
			}
		}
		return ver, nil
	}
	cur := s.version.Load()
	if cur <= 0 {
		return 1, nil
	}
	return cur, nil
}

func validateRule(r *Rule) error {
	r.Scope = strings.ToLower(strings.TrimSpace(r.Scope))
	switch r.Scope {
	case ScopeGlobal:
		r.ScopeID = 0
	case ScopePackage, ScopeUserPackage:
		if r.ScopeID <= 0 {
			return fmt.Errorf("%w: scope_id must be > 0 for scope %q", ErrInvalidInput, r.Scope)
		}
	default:
		return fmt.Errorf("%w: invalid scope %q", ErrInvalidInput, r.Scope)
	}
	r.Mode = strings.ToLower(strings.TrimSpace(r.Mode))
	if r.Mode != ModeSustained && r.Mode != ModeBurst {
		return fmt.Errorf("%w: invalid mode %q", ErrInvalidInput, r.Mode)
	}
	if r.ThresholdMbps <= 0 {
		return fmt.Errorf("%w: threshold_mbps must be > 0", ErrInvalidInput)
	}
	if r.LimitMbps <= 0 {
		return fmt.Errorf("%w: limit_mbps must be > 0", ErrInvalidInput)
	}
	if r.SustainSeconds <= 0 {
		r.SustainSeconds = 30
	}
	if r.WindowSeconds <= 0 {
		r.WindowSeconds = 60
	}
	if r.BurstCount <= 0 {
		r.BurstCount = 3
	}
	if r.DurationSeconds <= 0 {
		r.DurationSeconds = 300
	}
	if r.CooldownSeconds < 0 {
		r.CooldownSeconds = 0
	}
	return nil
}

// CreateRule validates and stores a SpeedMonitor rule.
func (s *Service) CreateRule(ctx context.Context, r Rule) (Rule, error) {
	if err := validateRule(&r); err != nil {
		return Rule{}, err
	}
	return s.store.CreateRule(ctx, r)
}

// UpdateRule validates and updates an existing SpeedMonitor rule.
func (s *Service) UpdateRule(ctx context.Context, r Rule) (Rule, error) {
	if r.ID <= 0 {
		return Rule{}, fmt.Errorf("%w: rule id is required", ErrInvalidInput)
	}
	if err := validateRule(&r); err != nil {
		return Rule{}, err
	}
	return s.store.UpdateRule(ctx, r)
}

// DeleteRule deletes a SpeedMonitor rule.
func (s *Service) DeleteRule(ctx context.Context, id int64) error {
	return s.store.DeleteRule(ctx, id)
}

// ListRules lists SpeedMonitor rules with optional scope/scope_id filter.
func (s *Service) ListRules(ctx context.Context, scope string, scopeID *int64) ([]Rule, error) {
	return s.store.ListRules(ctx, scope, scopeID)
}

// ListAudits lists speed_limit_audits rows.
func (s *Service) ListAudits(ctx context.Context, filter AuditFilter) ([]Audit, int, error) {
	return s.store.ListAudits(ctx, filter)
}

// ListActiveTempLimits returns a snapshot of currently active temporary speed limits.
func (s *Service) ListActiveTempLimits() []ActiveTempLimit {
	return s.monitor.listActive(s.now())
}

// PushUserPackage computes merged per-server limits for a single UserPackage and pushes
// ratelimit.push immediately to all affected servers (sending remove_emails to servers dropped since last push).
func (s *Service) PushUserPackage(ctx context.Context, userPackageID int64) error {
	user, pkg, nodes, err := s.store.GetUserLimitContext(ctx, userPackageID)
	if err != nil {
		return err
	}
	now := s.now()
	temp := s.monitor.getActive(userPackageID, now)
	return s.pushUserLimitDiff(ctx, user, pkg, nodes, temp, now)
}

// PushPackage recalculates and pushes limits for every active/degraded user instance in a package.
func (s *Service) PushPackage(ctx context.Context, packageID int64) error {
	ids, err := s.store.ListActiveUserPackagesByPackage(ctx, packageID)
	if err != nil {
		return err
	}
	var firstErr error
	for _, id := range ids {
		if err := s.PushUserPackage(ctx, id); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// OnUserPackageChanged satisfies billing.RateLimitHook.
func (s *Service) OnUserPackageChanged(ctx context.Context, userPackageID int64) error {
	return s.PushUserPackage(ctx, userPackageID)
}

func (s *Service) getServerPushLock(serverID int64) *sync.Mutex {
	s.srvMu.Lock()
	defer s.srvMu.Unlock()
	if s.serverPushLocks == nil {
		s.serverPushLocks = make(map[int64]*sync.Mutex)
	}
	mu, ok := s.serverPushLocks[serverID]
	if !ok {
		mu = &sync.Mutex{}
		s.serverPushLocks[serverID] = mu
	}
	return mu
}

// pushUserStateOnServer serializes live-state re-read, monotonic version allocation,
// and PushRateLimits per server so stale temp-limit pushes can never receive a higher
// version than a concurrent manual ReleaseTempLimit or expiry restore (CA1-R04).
func (s *Service) pushUserStateOnServer(ctx context.Context, serverID int64, user UserLimitOverride, pkg PackageLimitDefaults, nodes []ServerNodeLimit, forceRemove bool, now time.Time) error {
	if s.pusher == nil {
		return nil
	}
	mu := s.getServerPushLock(serverID)
	mu.Lock()
	defer mu.Unlock()

	liveNow := s.now()
	if liveNow.IsZero() {
		liveNow = now
	}
	if user.UserPackageID > 0 {
		if lu, lp, ln, err := s.store.GetUserLimitContext(ctx, user.UserPackageID); err == nil {
			user, pkg, nodes = lu, lp, ln
		}
	}
	perServerSpeed := resolvePerServerNodeSpeed(nodes)
	nodeSpeed, present := perServerSpeed[serverID]
	if forceRemove || (user.Status != "active" && user.Status != "degraded") || !present {
		ver, err := s.nextVersionForServer(ctx, serverID)
		if err != nil {
			return err
		}
		payload := PushPayload{
			Version:      ver,
			Users:        []PushUserLimit{},
			RemoveEmails: []string{user.CredentialEmail},
		}
		return s.pusher.PushRateLimits(ctx, serverID, payload)
	}
	liveTemp := s.monitor.getActive(user.UserPackageID, liveNow)
	eff := MergeEffectiveLimit(pkg, user, nodeSpeed, liveTemp, liveNow)
	ver, err := s.nextVersionForServer(ctx, serverID)
	if err != nil {
		return err
	}
	payload := PushPayload{
		Version: ver,
		Users: []PushUserLimit{
			{
				Email:             eff.CredentialEmail,
				SpeedLimitBPS:     eff.SpeedLimitBPS,
				TempSpeedLimitBPS: eff.TempSpeedLimitBPS,
				DeviceLimit:       eff.DeviceLimit,
				OnlineIPLimit:     eff.OnlineIPLimit,
				IPExceedAction:    eff.IPExceedAction,
				TempUntilUnix:     eff.TempUntilUnix,
			},
		},
	}
	return s.pusher.PushRateLimits(ctx, serverID, payload)
}

// OnUserPackageRemoved satisfies billing.RateLimitHook.
func (s *Service) OnUserPackageRemoved(ctx context.Context, credentialEmail string, serverIDs []int64) error {
	s.srvMu.Lock()
	prev := s.pushedServers[credentialEmail]
	delete(s.pushedServers, credentialEmail)
	s.srvMu.Unlock()

	targets := make(map[int64]struct{}, len(serverIDs)+len(prev))
	for _, sid := range serverIDs {
		targets[sid] = struct{}{}
	}
	for sid := range prev {
		targets[sid] = struct{}{}
	}
	if s.pusher == nil || len(targets) == 0 {
		return nil
	}
	sortedIDs := sortedKeys(targets)
	var firstErr error
	for _, sid := range sortedIDs {
		mu := s.getServerPushLock(sid)
		mu.Lock()
		ver, err := s.nextVersionForServer(ctx, sid)
		if err == nil {
			payload := PushPayload{
				Version:      ver,
				Users:        []PushUserLimit{},
				RemoveEmails: []string{credentialEmail},
			}
			err = s.pusher.PushRateLimits(ctx, sid, payload)
		}
		mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// OnPackageLimitsOrNodesChanged satisfies billing.ServerRateLimitHook by pushing an authoritative
// ReplaceAll rate-limit snapshot to every affected server (including removed old servers) (P1-06).
func (s *Service) OnPackageLimitsOrNodesChanged(ctx context.Context, _ int64, affectedServerIDs []int64, _ []string) error {
	if s.pusher == nil || len(affectedServerIDs) == 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(affectedServerIDs))
	for _, sid := range affectedServerIDs {
		if sid > 0 {
			seen[sid] = struct{}{}
		}
	}
	var firstErr error
	for _, sid := range sortedKeys(seen) {
		mu := s.getServerPushLock(sid)
		mu.Lock()
		snap, err := s.buildServerSnapshotLocked(ctx, sid, true)
		if err == nil {
			snap.ReplaceAll = true
			err = s.pusher.PushRateLimits(ctx, sid, *snap)
		}
		mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Service) pushUserLimitDiff(ctx context.Context, user UserLimitOverride, pkg PackageLimitDefaults, nodes []ServerNodeLimit, _ *ActiveTempLimit, now time.Time) error {
	if user.Status != "active" && user.Status != "degraded" {
		return s.OnUserPackageRemoved(ctx, user.CredentialEmail, extractServerIDs(nodes))
	}

	perServerSpeed := resolvePerServerNodeSpeed(nodes)
	newSet := make(map[int64]struct{}, len(perServerSpeed))
	for sid := range perServerSpeed {
		newSet[sid] = struct{}{}
	}

	s.srvMu.Lock()
	oldSet := s.pushedServers[user.CredentialEmail]
	s.pushedServers[user.CredentialEmail] = newSet
	s.srvMu.Unlock()

	removedServers := make([]int64, 0)
	for sid := range oldSet {
		if _, keep := newSet[sid]; !keep {
			removedServers = append(removedServers, sid)
		}
	}
	sort.Slice(removedServers, func(i, j int) bool { return removedServers[i] < removedServers[j] })

	if s.pusher == nil {
		return nil
	}

	var firstErr error
	for _, sid := range removedServers {
		if err := s.pushUserStateOnServer(ctx, sid, user, pkg, nodes, true, now); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	for _, sid := range sortedKeys(newSet) {
		if err := s.pushUserStateOnServer(ctx, sid, user, pkg, nodes, false, now); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// BuildServerSnapshot builds a deterministic Pull-mode rate-limit snapshot for serverID using the
// exact same resolvePerServerNodeSpeed + MergeEffectiveLimit logic as PushUserPackage, allocating
// a new strictly monotonic version.
func (s *Service) BuildServerSnapshot(ctx context.Context, serverID int64) (*PushPayload, error) {
	return s.buildServerSnapshot(ctx, serverID, true)
}

// BuildServerSnapshotReadOnly builds the same authoritative snapshot using CurrentVersion so
// steady-state Pull polling never bumps ratelimit_version_seq (R4-01).
func (s *Service) BuildServerSnapshotReadOnly(ctx context.Context, serverID int64) (*PushPayload, error) {
	return s.buildServerSnapshot(ctx, serverID, false)
}

// PushServerSnapshot acquires the per-server push lock across authoritative snapshot read,
// monotonic version allocation, and pushFn delivery so full snapshots strictly linearize
// with concurrent incremental PushUserPackage / OnUserPackageRemoved updates (R5-01).
func (s *Service) PushServerSnapshot(ctx context.Context, serverID int64, pushFn func(ctx context.Context, snap *PushPayload) error) (*PushPayload, error) {
	mu := s.getServerPushLock(serverID)
	mu.Lock()
	defer mu.Unlock()
	snap, err := s.buildServerSnapshotLocked(ctx, serverID, true)
	if err != nil {
		return nil, err
	}
	if pushFn != nil {
		if err := pushFn(ctx, snap); err != nil {
			return snap, err
		}
	}
	return snap, nil
}

func (s *Service) buildServerSnapshot(ctx context.Context, serverID int64, bumpVersion bool) (*PushPayload, error) {
	mu := s.getServerPushLock(serverID)
	mu.Lock()
	defer mu.Unlock()
	return s.buildServerSnapshotLocked(ctx, serverID, bumpVersion)
}

func (s *Service) buildServerSnapshotLocked(ctx context.Context, serverID int64, bumpVersion bool) (*PushPayload, error) {
	versionFor := func() (int64, error) {
		if bumpVersion {
			return s.nextVersionForServer(ctx, serverID)
		}
		return s.CurrentVersion(ctx, serverID)
	}
	type snapshotStore interface {
		ListServerUserLimitContexts(ctx context.Context, serverID int64, now time.Time) ([]ServerUserLimitContext, error)
	}
	ss, ok := s.store.(snapshotStore)
	if !ok {
		ver, err := versionFor()
		if err != nil {
			return nil, err
		}
		return &PushPayload{Version: ver, Users: []PushUserLimit{}}, nil
	}
	now := s.now()
	contexts, err := ss.ListServerUserLimitContexts(ctx, serverID, now)
	if err != nil {
		return nil, err
	}
	users := make([]PushUserLimit, 0, len(contexts))
	for _, uc := range contexts {
		perServer := resolvePerServerNodeSpeed(uc.Nodes)
		nodeSpeed, ok := perServer[serverID]
		if !ok {
			nodeSpeed = -1
		}
		temp := s.monitor.getActive(uc.User.UserPackageID, now)
		eff := MergeEffectiveLimit(uc.Pkg, uc.User, nodeSpeed, temp, now)
		users = append(users, PushUserLimit{
			Email:             eff.CredentialEmail,
			SpeedLimitBPS:     eff.SpeedLimitBPS,
			TempSpeedLimitBPS: eff.TempSpeedLimitBPS,
			DeviceLimit:       eff.DeviceLimit,
			OnlineIPLimit:     eff.OnlineIPLimit,
			IPExceedAction:    eff.IPExceedAction,
			TempUntilUnix:     eff.TempUntilUnix,
		})
	}
	ver, err := versionFor()
	if err != nil {
		return nil, err
	}
	return &PushPayload{
		Version:    ver,
		ReplaceAll: true,
		Users:      users,
	}, nil
}

// EvaluateSpeedReport feeds an Agent stats.report window through the SpeedMonitor state machine.
// It sweeps expired temporary limits first, batch-loads user contexts (O3-01), evaluates sustained
// & burst rules with two-phase Dry-Run + OnTxCommit apply when inside a SQLite tx (R3-01),
// triggers ratelimit.push + applied audit on violation, and returns all newly emitted audits.
func (s *Service) EvaluateSpeedReport(ctx context.Context, report SpeedReport) ([]Audit, error) {
	now := s.now()
	emitted, err := s.SweepExpired(ctx)
	if err != nil {
		return emitted, err
	}

	winStart := report.WindowStart.UTC()
	winEnd := report.WindowEnd.UTC()
	if winEnd.IsZero() {
		winEnd = now
	}
	if winStart.IsZero() || winStart.After(winEnd) {
		winStart = winEnd
	}
	windowDurSec := winEnd.Sub(winStart).Seconds()

	allRules, err := s.store.ListRules(ctx, "", nil)
	if err != nil {
		return emitted, err
	}

	// Aggregate multiple inbound sub-stream samples belonging to the same credential email
	// within this reporting window so cross-inbound bandwidth is measured accurately and
	// burst counters only record at most one hit per window.
	aggOrder := make([]string, 0, len(report.Samples))
	aggByEmail := make(map[string]UserSpeedSample, len(report.Samples))
	for _, sample := range report.Samples {
		email := strings.TrimSpace(sample.Email)
		if email == "" {
			continue
		}
		cur, exists := aggByEmail[email]
		if !exists {
			aggOrder = append(aggOrder, email)
			cur.Email = email
		}
		if sample.UpBytes > 0 {
			cur.UpBytes += sample.UpBytes
		}
		if sample.DownBytes > 0 {
			cur.DownBytes += sample.DownBytes
		}
		if sample.PeakUpBPS > 0 {
			cur.PeakUpBPS += sample.PeakUpBPS
		}
		if sample.PeakDownBPS > 0 {
			cur.PeakDownBPS += sample.PeakDownBPS
		}
		aggByEmail[email] = cur
	}

	// O3-01: Batch-prefetch all email contexts before looping to avoid N+1 SQL queries inside stats tx.
	type batchContextStore interface {
		GetUserLimitContextsByEmails(ctx context.Context, emails []string) (map[string]ServerUserLimitContext, error)
	}
	var ctxByEmail map[string]ServerUserLimitContext
	if bcs, ok := s.store.(batchContextStore); ok && len(aggOrder) > 0 {
		loaded, berr := bcs.GetUserLimitContextsByEmails(ctx, aggOrder)
		if berr != nil {
			return emitted, berr
		}
		ctxByEmail = loaded
	}

	inTx := storage.TxFromContext(ctx) != nil
	postCtx := storage.WithoutTx(ctx)
	pendingPatches := make([]*monitorPatch, 0)
	type pendingPush struct {
		user    UserLimitOverride
		pkg     PackageLimitDefaults
		nodes   []ServerNodeLimit
		trigger *ActiveTempLimit
	}
	pendingPushes := make([]pendingPush, 0)

	for _, email := range aggOrder {
		sample := aggByEmail[email]
		var (
			user  UserLimitOverride
			pkg   PackageLimitDefaults
			nodes []ServerNodeLimit
		)
		if ctxByEmail != nil {
			uc, found := ctxByEmail[email]
			if !found {
				continue
			}
			user, pkg, nodes = uc.User, uc.Pkg, uc.Nodes
		} else {
			var gerr error
			user, pkg, nodes, gerr = s.store.GetUserLimitContextByEmail(ctx, email)
			if gerr != nil {
				continue
			}
		}
		if user.Status != "active" && user.Status != "degraded" {
			continue
		}

		observedMbps := sampleObservedMbps(sample, windowDurSec)
		resolvedRules := resolveEffectiveRules(allRules, user.PackageID, user.UserPackageID)
		if len(resolvedRules) == 0 {
			continue
		}

		// R3-01: Inside an outer SQLite tx, compute Dry-Run patch without mutating SpeedMonitor memory.
		triggered, patch := s.monitor.evaluateDryRun(user, nodes, resolvedRules, observedMbps, winStart, winEnd, now)
		if inTx {
			if patch != nil {
				pendingPatches = append(pendingPatches, patch)
			}
		} else {
			s.monitor.applyPatch(patch)
		}
		if triggered == nil {
			continue
		}

		if inTx {
			pendingPushes = append(pendingPushes, pendingPush{user: user, pkg: pkg, nodes: nodes, trigger: triggered})
		} else {
			_ = s.pushUserLimitDiff(ctx, user, pkg, nodes, triggered, now)
		}
		upID := user.UserPackageID
		ruleID := triggered.RuleID
		srvID := report.ServerID
		expAt := triggered.ExpiresAt
		audit, err := s.store.InsertAudit(ctx, Audit{
			ServerID:         ptrIfPos(srvID),
			UserPackageID:    &upID,
			Username:         user.Username,
			CredentialEmail:  user.CredentialEmail,
			RuleID:           ptrIfPos(ruleID),
			TriggerMode:      triggered.TriggerMode,
			ObservedMbps:     observedMbps,
			AppliedLimitMbps: triggered.LimitMbps,
			DurationSeconds:  triggered.DurationSeconds,
			Action:           AuditApplied,
			Detail:           fmt.Sprintf("auto-limit triggered (%s) at %.2f Mbps -> %.2f Mbps for %ds", triggered.TriggerMode, observedMbps, triggered.LimitMbps, triggered.DurationSeconds),
			TriggeredAt:      now,
			ExpiresAt:        &expAt,
		})
		if err != nil {
			return emitted, err
		}
		emitted = append(emitted, audit)
	}
	if inTx && len(pendingPushes) > 0 {
		if marker := s.getDirtyMarker(); marker != nil {
			dirtySet := make(map[int64]struct{})
			for _, pp := range pendingPushes {
				for _, sid := range extractServerIDs(pp.nodes) {
					if sid > 0 {
						dirtySet[sid] = struct{}{}
					}
				}
				for _, sid := range pp.trigger.ServerIDs {
					if sid > 0 {
						dirtySet[sid] = struct{}{}
					}
				}
			}
			if len(dirtySet) > 0 {
				if err := marker(ctx, sortedKeys(dirtySet), "speed_monitor_applied"); err != nil {
					return emitted, err
				}
			}
		}
	}
	if inTx && (len(pendingPatches) > 0 || len(pendingPushes) > 0) {
		patchesCopy := pendingPatches
		pushesCopy := pendingPushes
		storage.OnTxCommit(ctx, func() {
			for _, p := range patchesCopy {
				s.monitor.applyPatch(p)
			}
			if len(pushesCopy) == 0 {
				return
			}
			runPushes := func() {
				for _, pp := range pushesCopy {
					_ = s.pushUserLimitDiff(postCtx, pp.user, pp.pkg, pp.nodes, pp.trigger, now)
				}
			}
			if disp := s.getPostCommitDispatcher(); disp != nil {
				disp(runPushes)
			} else {
				runPushes()
			}
		})
	}
	return emitted, nil
}

// SweepExpired restores normal limits for any temporary SpeedMonitor limits whose expires_at has passed.
// When called inside an active SQLite tx, memory mutation and remote pushes are deferred to OnTxCommit.
func (s *Service) SweepExpired(ctx context.Context) ([]Audit, error) {
	now := s.now()
	inTx := storage.TxFromContext(ctx) != nil
	var expired []ActiveTempLimit
	if inTx {
		expired = s.monitor.peekExpired(now)
	} else {
		expired = s.monitor.popExpired(now)
	}
	if len(expired) == 0 {
		return nil, nil
	}
	expiredIDs := make([]int64, 0, len(expired))
	audits := make([]Audit, 0, len(expired))
	postCtx := storage.WithoutTx(ctx)
	for _, temp := range expired {
		expiredIDs = append(expiredIDs, temp.UserPackageID)
		if !inTx {
			s.pushExpiredRestore(ctx, temp, now)
		}
		upID := temp.UserPackageID
		ruleID := temp.RuleID
		expAt := temp.ExpiresAt
		audit, err := s.store.InsertAudit(ctx, Audit{
			UserPackageID:    &upID,
			Username:         temp.Username,
			CredentialEmail:  temp.CredentialEmail,
			RuleID:           ptrIfPos(ruleID),
			TriggerMode:      temp.TriggerMode,
			ObservedMbps:     temp.ObservedMbps,
			AppliedLimitMbps: temp.LimitMbps,
			DurationSeconds:  temp.DurationSeconds,
			Action:           AuditExpired,
			Detail:           "temporary auto-limit expired; normal rate limit restored",
			TriggeredAt:      now,
			ExpiresAt:        &expAt,
		})
		if err != nil {
			return audits, err
		}
		audits = append(audits, audit)
	}
	if inTx {
		if marker := s.getDirtyMarker(); marker != nil {
			dirtySet := make(map[int64]struct{})
			for _, temp := range expired {
				for _, sid := range temp.ServerIDs {
					if sid > 0 {
						dirtySet[sid] = struct{}{}
					}
				}
				if _, _, nodes, gerr := s.store.GetUserLimitContext(ctx, temp.UserPackageID); gerr == nil {
					for _, sid := range extractServerIDs(nodes) {
						if sid > 0 {
							dirtySet[sid] = struct{}{}
						}
					}
				}
			}
			if len(dirtySet) > 0 {
				if err := marker(ctx, sortedKeys(dirtySet), "speed_monitor_expired"); err != nil {
					return audits, err
				}
			}
		}
		expiredCopy := append([]ActiveTempLimit(nil), expired...)
		storage.OnTxCommit(ctx, func() {
			s.monitor.applyExpired(expiredIDs, now)
			runRestore := func() {
				for _, temp := range expiredCopy {
					s.pushExpiredRestore(postCtx, temp, now)
				}
			}
			if disp := s.getPostCommitDispatcher(); disp != nil {
				disp(runRestore)
			} else {
				runRestore()
			}
		})
	}
	return audits, nil
}

func (s *Service) pushExpiredRestore(ctx context.Context, temp ActiveTempLimit, now time.Time) {
	user, pkg, nodes, err := s.store.GetUserLimitContext(ctx, temp.UserPackageID)
	if err == nil {
		_ = s.pushUserLimitDiff(ctx, user, pkg, nodes, nil, now)
		return
	}
	if s.pusher != nil {
		for _, sid := range temp.ServerIDs {
			mu := s.getServerPushLock(sid)
			mu.Lock()
			if ver, verr := s.nextVersionForServer(ctx, sid); verr == nil {
				_ = s.pusher.PushRateLimits(ctx, sid, PushPayload{
					Version:      ver,
					Users:        []PushUserLimit{},
					RemoveEmails: []string{temp.CredentialEmail},
				})
			}
			mu.Unlock()
		}
	}
}

// ReleaseTempLimit manually clears an active temporary speed limit, pushes restored normal limits,
// and records a "released" audit entry.
func (s *Service) ReleaseTempLimit(ctx context.Context, userPackageID int64, operator string) (*Audit, error) {
	now := s.now()
	temp := s.monitor.release(userPackageID, now)
	if temp == nil {
		return nil, ErrNotFound
	}
	user, pkg, nodes, err := s.store.GetUserLimitContext(ctx, userPackageID)
	if err == nil {
		_ = s.pushUserLimitDiff(ctx, user, pkg, nodes, nil, now)
	}
	upID := temp.UserPackageID
	ruleID := temp.RuleID
	detail := "temporary auto-limit manually released"
	if strings.TrimSpace(operator) != "" {
		detail += " by " + strings.TrimSpace(operator)
	}
	audit, err := s.store.InsertAudit(ctx, Audit{
		UserPackageID:    &upID,
		Username:         temp.Username,
		CredentialEmail:  temp.CredentialEmail,
		RuleID:           ptrIfPos(ruleID),
		TriggerMode:      ModeManual,
		ObservedMbps:     temp.ObservedMbps,
		AppliedLimitMbps: 0,
		DurationSeconds:  temp.DurationSeconds,
		Action:           AuditReleased,
		Detail:           detail,
		TriggeredAt:      now,
	})
	if err != nil {
		return nil, err
	}
	return &audit, nil
}

// RunScheduler runs periodic expiry recovery until ctx is cancelled.
func (s *Service) RunScheduler(ctx context.Context) {
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = s.SweepExpired(ctx)
		}
	}
}

// StartScheduler starts periodic expiry recovery in a background goroutine until ctx is cancelled.
func (s *Service) StartScheduler(ctx context.Context) {
	go s.RunScheduler(ctx)
}

func sampleObservedMbps(sample UserSpeedSample, windowDurSec float64) float64 {
	var bestBPS int64
	if sample.PeakDownBPS > bestBPS {
		bestBPS = sample.PeakDownBPS
	}
	if sample.PeakUpBPS > bestBPS {
		bestBPS = sample.PeakUpBPS
	}
	if windowDurSec > 0 {
		if sample.DownBytes > 0 {
			avgDown := int64(float64(sample.DownBytes) / windowDurSec)
			if avgDown > bestBPS {
				bestBPS = avgDown
			}
		}
		if sample.UpBytes > 0 {
			avgUp := int64(float64(sample.UpBytes) / windowDurSec)
			if avgUp > bestBPS {
				bestBPS = avgUp
			}
		}
	}
	return BytesPerSecToMbps(bestBPS)
}

func resolveEffectiveRules(all []Rule, packageID, userPackageID int64) []Rule {
	// Per mode (sustained, burst), select finest scope: user_package > package > global.
	// A matching disabled rule at a finer scope explicitly disables that mode for that scope.
	modes := []string{ModeSustained, ModeBurst}
	resolved := make([]Rule, 0, len(modes))
	for _, mode := range modes {
		var winner *Rule
		bestRank := 0
		for i := range all {
			r := &all[i]
			if r.Mode != mode {
				continue
			}
			var rank int
			switch r.Scope {
			case ScopeUserPackage:
				if r.ScopeID == userPackageID {
					rank = 3
				}
			case ScopePackage:
				if r.ScopeID == packageID {
					rank = 2
				}
			case ScopeGlobal:
				rank = 1
			}
			if rank > bestRank {
				bestRank = rank
				winner = r
			}
		}
		if winner != nil && winner.Enabled {
			resolved = append(resolved, *winner)
		}
	}
	return resolved
}

func sortedKeys(m map[int64]struct{}) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func extractServerIDs(nodes []ServerNodeLimit) []int64 {
	seen := make(map[int64]struct{}, len(nodes))
	for _, n := range nodes {
		seen[n.ServerID] = struct{}{}
	}
	return sortedKeys(seen)
}

func ptrIfPos(v int64) *int64 {
	if v <= 0 {
		return nil
	}
	cp := v
	return &cp
}
