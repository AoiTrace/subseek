package billing

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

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

	enforceMu sync.Mutex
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
	return s.store.UpdatePackage(ctx, p)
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
	return s.store.ReplacePackageNodes(ctx, packageID, nodes)
}

// ListPackageNodes lists joined package node settings and inbound metadata.
func (s *Service) ListPackageNodes(ctx context.Context, packageID int64) ([]InboundNodeInfo, error) {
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

	if err := s.syncUpsertCredentials(ctx, created, pkg.ID); err == nil {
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
		if err := s.syncUpsertCredentials(ctx, updated, updated.PackageID); err == nil {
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
		up.CycleResetAt = next
		if _, err := s.store.UpdateUserPackage(ctx, up); err != nil {
			return fixed, err
		}
		fixed++
	}
	return fixed, nil
}

// ListUserPackages lists user packages for a given username (or all if empty; callers must enforce auth).
func (s *Service) ListUserPackages(ctx context.Context, username string) ([]UserPackage, error) {
	return s.store.ListUserPackages(ctx, username)
}

// UpdateUserPackage updates overrides/metadata/status on a UserPackage and pushes deltas immediately.
func (s *Service) UpdateUserPackage(ctx context.Context, id int64, req UpdateUserPackageRequest) (UserPackage, error) {
	up, err := s.store.GetUserPackage(ctx, id)
	if err != nil {
		return UserPackage{}, err
	}
	prevStatus := up.Status
	limitChanged := false

	if req.Label != nil {
		up.Label = strings.TrimSpace(*req.Label)
	}
	if req.TrafficLimitBytes != nil {
		if *req.TrafficLimitBytes < 0 {
			return UserPackage{}, fmt.Errorf("%w: traffic_limit_bytes must be >= 0", ErrInvalidInput)
		}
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
		limitChanged = true
	}
	if req.DeviceOverride != nil {
		up.DeviceOverride = *req.DeviceOverride
		limitChanged = true
	}
	if req.OnlineIPOverride != nil {
		up.OnlineIPOverride = *req.OnlineIPOverride
		limitChanged = true
	}
	if req.SubShortCode != nil {
		up.SubShortCode = strings.TrimSpace(*req.SubShortCode)
	}
	if req.Status != nil {
		st := strings.TrimSpace(*req.Status)
		switch st {
		case StatusActive, StatusExpired, StatusExhausted, StatusDisabled, StatusDegraded:
			up.Status = st
		default:
			return UserPackage{}, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, st)
		}
	}

	updated, err := s.store.UpdateUserPackage(ctx, up)
	if err != nil {
		return UserPackage{}, err
	}

	if prevStatus != updated.Status {
		if updated.Status == StatusDisabled || updated.Status == StatusExpired || updated.Status == StatusExhausted {
			targets, _ := s.store.GetInboundTargets(ctx, updated.PackageID)
			if err := s.syncRemoveCredentials(ctx, updated.CredentialEmail, targets); err == nil {
				updated.CredentialsSynced = true
				_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, true)
			} else {
				updated.CredentialsSynced = false
				_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, false)
			}
			if s.rateLimitHook != nil {
				_ = s.rateLimitHook.OnUserPackageRemoved(ctx, updated.CredentialEmail, uniqueServerIDs(targets))
			}
		} else if updated.Status == StatusActive {
			if err := s.syncUpsertCredentials(ctx, updated, updated.PackageID); err == nil {
				updated.CredentialsSynced = true
				_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, true)
			}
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
	up, err := s.store.GetUserPackage(ctx, id)
	if err != nil {
		return UserPackage{}, err
	}
	pkg, err := s.store.GetPackage(ctx, up.PackageID)
	if err != nil {
		return UserPackage{}, err
	}

	now := s.now()
	prevStatus := up.Status
	applyRenewFields(&up, pkg, req.AddDays, req.AddTraffic, req.ResetUsage, now)

	updated, err := s.store.UpdateUserPackage(ctx, up)
	if err != nil {
		return UserPackage{}, err
	}
	if updated.Status == StatusActive && (prevStatus != StatusActive || !updated.CredentialsSynced) {
		if err := s.syncUpsertCredentials(ctx, updated, updated.PackageID); err == nil {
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

// DeleteUserPackage removes credentials from all associated servers and deletes the instance.
func (s *Service) DeleteUserPackage(ctx context.Context, id int64) error {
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

// ApplyStatsReport ingests traffic increments for user packages, computes billed traffic using
// direction (down vs both) and node multiplier (override > inbound default), and immediately enforces
// expiry/exhaustion revocation or fallback downgrade.
func (s *Service) ApplyStatsReport(ctx context.Context, report StatsReport) (*ApplyResult, error) {
	result := &ApplyResult{}
	touchedIDs := make(map[int64]struct{})
	pkgCache := make(map[int64]Package)
	now := s.now()

	for _, delta := range report.UserDeltas {
		email := strings.TrimSpace(delta.Email)
		if email == "" {
			continue
		}
		upBytes := delta.UpBytes
		downBytes := delta.DownBytes
		if upBytes < 0 {
			upBytes = 0
		}
		if downBytes < 0 {
			downBytes = 0
		}
		if upBytes == 0 && downBytes == 0 {
			continue
		}

		up, err := s.store.GetUserPackageByEmail(ctx, email)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				result.SkippedEmails = append(result.SkippedEmails, email)
				continue
			}
			return result, err
		}

		pkg, ok := pkgCache[up.PackageID]
		if !ok {
			pkg, err = s.store.GetPackage(ctx, up.PackageID)
			if err != nil {
				return result, err
			}
			pkgCache[up.PackageID] = pkg
		}

		multiplier := 1.0
		if strings.TrimSpace(delta.InboundTag) != "" {
			override, def, found, err := s.store.LookupNodeMultiplier(ctx, up.PackageID, report.ServerID, delta.InboundTag)
			if err != nil {
				return result, err
			}
			if found {
				multiplier = ResolveMultiplier(override, def)
			}
		}
		billed := CalculateBilledBytes(pkg.BillingDirection, upBytes, downBytes, multiplier)
		if _, err := s.store.AddUserPackageUsage(ctx, up.ID, upBytes, downBytes, billed, now); err != nil {
			return result, err
		}
		result.ProcessedUsers++
		result.TotalBilled += billed
		touchedIDs[up.ID] = struct{}{}
	}

	if len(touchedIDs) > 0 {
		enforceReport := &EnforceReport{}
		s.enforceMu.Lock()
		for id := range touchedIDs {
			up, err := s.store.GetUserPackage(ctx, id)
			if err != nil {
				continue
			}
			enforceReport.CheckedCount++
			if act := s.enforceOne(ctx, up, now, pkgCache); act != nil {
				tallyEnforceAction(enforceReport, *act)
			}
		}
		s.enforceMu.Unlock()
		result.EnforceReport = enforceReport
	}
	return result, nil
}

// ScanAndEnforce executes due cycle resets and enforces expiry/exhaustion across all active and degraded instances.
func (s *Service) ScanAndEnforce(ctx context.Context) (*EnforceReport, error) {
	s.enforceMu.Lock()
	defer s.enforceMu.Unlock()

	now := s.now()
	report := &EnforceReport{}
	pkgCache := make(map[int64]Package)

	dueResets, err := s.store.ListDueResetUserPackages(ctx, now)
	if err != nil {
		return report, err
	}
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
		notExpired := up.ExpiresAt == nil || up.ExpiresAt.After(now)
		restoreActive := up.Status == StatusExhausted && notExpired
		updated, err := s.store.ResetUserPackageCycle(ctx, up.ID, nextReset, restoreActive, now)
		if err != nil {
			continue
		}
		act := EnforceAction{
			UserPackageID:   updated.ID,
			Username:        updated.Username,
			CredentialEmail: updated.CredentialEmail,
			Action:          "reset",
		}
		if restoreActive {
			targets, _ := s.store.GetInboundTargets(ctx, updated.PackageID)
			if err := s.syncUpsertCredentials(ctx, updated, updated.PackageID); err == nil {
				_ = s.store.SetUserPackageCredentialsSynced(ctx, updated.ID, true)
				act.UpsertedCount = len(targets)
			} else {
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
	for _, up := range instances {
		report.CheckedCount++
		if act := s.enforceOne(ctx, up, now, pkgCache); act != nil {
			tallyEnforceAction(report, *act)
		}
	}
	return report, nil
}

func (s *Service) enforceOne(ctx context.Context, up UserPackage, now time.Time, pkgCache map[int64]Package) *EnforceAction {
	// Retry credential removal if a previous revoke attempt failed.
	if (up.Status == StatusExpired || up.Status == StatusExhausted) && !up.CredentialsSynced {
		targets, err := s.store.GetInboundTargets(ctx, up.PackageID)
		if err != nil {
			return &EnforceAction{
				UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
				Action: up.Status, Error: err.Error(),
			}
		}
		if err := s.syncRemoveCredentials(ctx, up.CredentialEmail, targets); err != nil {
			return &EnforceAction{
				UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
				Action: up.Status, Error: err.Error(),
			}
		}
		_ = s.store.SetUserPackageCredentialsSynced(ctx, up.ID, true)
		return &EnforceAction{
			UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
			Action: up.Status, RemovedCount: len(targets),
		}
	}

	if up.Status != StatusActive && up.Status != StatusDegraded {
		return nil
	}

	pkg, ok := pkgCache[up.PackageID]
	if !ok {
		var err error
		pkg, err = s.store.GetPackage(ctx, up.PackageID)
		if err != nil {
			return nil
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
		return nil
	}

	oldTargets, err := s.store.GetInboundTargets(ctx, up.PackageID)
	if err != nil {
		return &EnforceAction{
			UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
			Action: reason, Error: err.Error(),
		}
	}

	// Fallback package downgrade when configured (and not already degraded onto itself).
	if up.Status == StatusActive && pkg.FallbackPackageID != nil && *pkg.FallbackPackageID > 0 && *pkg.FallbackPackageID != pkg.ID {
		fbPkg, fbErr := s.store.GetPackage(ctx, *pkg.FallbackPackageID)
		if fbErr == nil && fbPkg.Enabled {
			degraded, transitioned, dErr := s.store.DegradeUserPackage(ctx, up.ID, []string{StatusActive}, fbPkg, now)
			if dErr != nil {
				return &EnforceAction{
					UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
					Action: "degraded", FromPackageID: pkg.ID, ToPackageID: fbPkg.ID, Error: dErr.Error(),
				}
			}
			if !transitioned {
				return nil
			}
			newTargets, _ := s.store.GetInboundTargets(ctx, fbPkg.ID)
			removeDiff := diffTargets(oldTargets, newTargets)
			var pushErr error
			if len(removeDiff) > 0 {
				pushErr = s.syncRemoveCredentials(ctx, degraded.CredentialEmail, removeDiff)
			}
			if len(newTargets) > 0 {
				if err := s.syncUpsertCredentials(ctx, degraded, fbPkg.ID); err != nil && pushErr == nil {
					pushErr = err
				}
			}
			if pushErr == nil {
				_ = s.store.SetUserPackageCredentialsSynced(ctx, degraded.ID, true)
			}
			if s.rateLimitHook != nil {
				_ = s.rateLimitHook.OnUserPackageChanged(ctx, degraded.ID)
			}
			act := &EnforceAction{
				UserPackageID:   degraded.ID,
				Username:        degraded.Username,
				CredentialEmail: degraded.CredentialEmail,
				Action:          "degraded",
				FromPackageID:   pkg.ID,
				ToPackageID:     fbPkg.ID,
				RemovedCount:    len(removeDiff),
				UpsertedCount:   len(newTargets),
			}
			if pushErr != nil {
				act.Error = pushErr.Error()
			}
			return act
		}
	}

	// Hard revoke: atomically mark expired/exhausted and remove user credentials from all associated servers.
	transitioned, err := s.store.TransitionStatus(ctx, up.ID, []string{StatusActive, StatusDegraded}, reason, false, now)
	if err != nil {
		return &EnforceAction{
			UserPackageID: up.ID, Username: up.Username, CredentialEmail: up.CredentialEmail,
			Action: reason, Error: err.Error(),
		}
	}
	if !transitioned {
		return nil
	}
	pushErr := s.syncRemoveCredentials(ctx, up.CredentialEmail, oldTargets)
	if pushErr == nil {
		_ = s.store.SetUserPackageCredentialsSynced(ctx, up.ID, true)
	}
	if s.rateLimitHook != nil {
		_ = s.rateLimitHook.OnUserPackageRemoved(ctx, up.CredentialEmail, uniqueServerIDs(oldTargets))
	}
	act := &EnforceAction{
		UserPackageID:   up.ID,
		Username:        up.Username,
		CredentialEmail: up.CredentialEmail,
		Action:          reason,
		FromPackageID:   pkg.ID,
		RemovedCount:    len(oldTargets),
	}
	if pushErr != nil {
		act.Error = pushErr.Error()
	}
	return act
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

// StartScheduler runs ScanAndEnforce periodically until ctx is cancelled.
func (s *Service) StartScheduler(ctx context.Context) {
	ticker := time.NewTicker(s.pollInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.ScanAndEnforce(ctx)
			}
		}
	}()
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
	case up.Status == StatusDisabled:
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
		if err := s.syncUpsertCredentials(ctx, *up, up.PackageID); err == nil {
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

func (s *Service) syncRemoveCredentials(ctx context.Context, email string, targets []InboundTarget) error {
	if s.pusher == nil || len(targets) == 0 {
		return nil
	}
	return s.pusher.RemoveUserFromServers(ctx, email, targets)
}

func (s *Service) syncUpsertCredentials(ctx context.Context, up UserPackage, packageID int64) error {
	if s.pusher == nil {
		return nil
	}
	targets, err := s.store.GetInboundTargets(ctx, packageID)
	if err != nil || len(targets) == 0 {
		return err
	}
	return s.pusher.UpsertUserOnServers(ctx, UserCredential{
		UserPackageID:    up.ID,
		Username:         up.Username,
		CredentialEmail:  up.CredentialEmail,
		CredentialUUID:   up.CredentialUUID,
		CredentialSecret: up.CredentialSecret,
	}, targets)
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
