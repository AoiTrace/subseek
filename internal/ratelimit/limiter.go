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

	// Tracks the last set of server IDs a credential_email was pushed to, for diff removal.
	srvMu         sync.Mutex
	pushedServers map[string]map[int64]struct{}

	monitor *speedMonitor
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
		store:         store,
		pusher:        pusher,
		nowFn:         func() time.Time { return time.Now().UTC() },
		pollInterval:  10 * time.Second,
		pushedServers: make(map[string]map[int64]struct{}),
		monitor:       newSpeedMonitor(),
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

func (s *Service) nextVersion() int64 {
	return s.version.Add(1)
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
		payload := PushPayload{
			Version:      s.nextVersion(),
			Users:        []PushUserLimit{},
			RemoveEmails: []string{credentialEmail},
		}
		if err := s.pusher.PushRateLimits(ctx, sid, payload); err != nil && firstErr == nil {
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
		snap, err := s.BuildServerSnapshot(ctx, sid)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		snap.ReplaceAll = true
		if err := s.pusher.PushRateLimits(ctx, sid, *snap); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Service) pushUserLimitDiff(ctx context.Context, user UserLimitOverride, pkg PackageLimitDefaults, nodes []ServerNodeLimit, temp *ActiveTempLimit, now time.Time) error {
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
		payload := PushPayload{
			Version:      s.nextVersion(),
			Users:        []PushUserLimit{},
			RemoveEmails: []string{user.CredentialEmail},
		}
		if err := s.pusher.PushRateLimits(ctx, sid, payload); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	for _, sid := range sortedKeys(newSet) {
		eff := MergeEffectiveLimit(pkg, user, perServerSpeed[sid], temp, now)
		payload := PushPayload{
			Version: s.nextVersion(),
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
		if err := s.pusher.PushRateLimits(ctx, sid, payload); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// BuildServerSnapshot builds a deterministic Pull-mode rate-limit snapshot for serverID using the
// exact same resolvePerServerNodeSpeed + MergeEffectiveLimit logic as PushUserPackage.
func (s *Service) BuildServerSnapshot(ctx context.Context, serverID int64) (*PushPayload, error) {
	type snapshotStore interface {
		ListServerUserLimitContexts(ctx context.Context, serverID int64, now time.Time) ([]ServerUserLimitContext, error)
	}
	ss, ok := s.store.(snapshotStore)
	if !ok {
		return &PushPayload{Version: s.nextVersion(), Users: []PushUserLimit{}}, nil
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
	return &PushPayload{
		Version:    s.nextVersion(),
		ReplaceAll: true,
		Users:      users,
	}, nil
}

// EvaluateSpeedReport feeds an Agent stats.report window through the SpeedMonitor state machine.
// It sweeps expired temporary limits first, evaluates sustained & burst rules per user,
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

	for _, email := range aggOrder {
		sample := aggByEmail[email]
		user, pkg, nodes, err := s.store.GetUserLimitContextByEmail(ctx, email)
		if err != nil {
			continue
		}
		if user.Status != "active" && user.Status != "degraded" {
			continue
		}

		observedMbps := sampleObservedMbps(sample, windowDurSec)
		resolvedRules := resolveEffectiveRules(allRules, user.PackageID, user.UserPackageID)
		if len(resolvedRules) == 0 {
			continue
		}

		triggered := s.monitor.evaluate(user, nodes, resolvedRules, observedMbps, winStart, winEnd, now)
		if triggered == nil {
			continue
		}

		// P0-01: Defer network ratelimit.push RPC strictly until after any enclosing stats tx commits.
		if storage.TxFromContext(ctx) != nil {
			postCtx := storage.WithoutTx(ctx)
			uCopy, pCopy, nCopy, tCopy := user, pkg, nodes, triggered
			if !storage.OnTxCommit(ctx, func() { _ = s.pushUserLimitDiff(postCtx, uCopy, pCopy, nCopy, tCopy, now) }) {
				_ = s.pushUserLimitDiff(postCtx, uCopy, pCopy, nCopy, tCopy, now)
			}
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
	return emitted, nil
}

// SweepExpired restores normal limits for any temporary SpeedMonitor limits whose expires_at has passed.
func (s *Service) SweepExpired(ctx context.Context) ([]Audit, error) {
	now := s.now()
	expired := s.monitor.popExpired(now)
	if len(expired) == 0 {
		return nil, nil
	}
	audits := make([]Audit, 0, len(expired))
	for _, temp := range expired {
		user, pkg, nodes, err := s.store.GetUserLimitContext(ctx, temp.UserPackageID)
		if err == nil {
			_ = s.pushUserLimitDiff(ctx, user, pkg, nodes, nil, now)
		} else if s.pusher != nil {
			for _, sid := range temp.ServerIDs {
				_ = s.pusher.PushRateLimits(ctx, sid, PushPayload{
					Version:      s.nextVersion(),
					Users:        []PushUserLimit{},
					RemoveEmails: []string{temp.CredentialEmail},
				})
			}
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
	return audits, nil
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

// StartScheduler runs periodic expiry recovery until ctx is cancelled.
func (s *Service) StartScheduler(ctx context.Context) {
	ticker := time.NewTicker(s.pollInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.SweepExpired(ctx)
			}
		}
	}()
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
