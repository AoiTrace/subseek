package ratelimit

import (
	"context"
	"testing"
	"time"
)

type stubRLStore struct {
	rules []Rule
	user  UserLimitOverride
	pkg   PackageLimitDefaults
	nodes []ServerNodeLimit
}

func (s *stubRLStore) CreateRule(context.Context, Rule) (Rule, error)                 { return Rule{}, nil }
func (s *stubRLStore) UpdateRule(context.Context, Rule) (Rule, error)                 { return Rule{}, nil }
func (s *stubRLStore) DeleteRule(context.Context, int64) error                        { return nil }
func (s *stubRLStore) GetRule(context.Context, int64) (Rule, error)                   { return Rule{}, nil }
func (s *stubRLStore) ListRules(context.Context, string, *int64) ([]Rule, error)      { return s.rules, nil }
func (s *stubRLStore) InsertAudit(_ context.Context, a Audit) (Audit, error)          { return a, nil }
func (s *stubRLStore) ListAudits(context.Context, AuditFilter) ([]Audit, int, error)  { return nil, 0, nil }
func (s *stubRLStore) GetUserLimitContext(context.Context, int64) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error) {
	return s.user, s.pkg, s.nodes, nil
}
func (s *stubRLStore) GetUserLimitContextByEmail(context.Context, string) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error) {
	return s.user, s.pkg, s.nodes, nil
}
func (s *stubRLStore) ListActiveUserPackagesByPackage(context.Context, int64) ([]int64, error) {
	return []int64{s.user.UserPackageID}, nil
}

func TestPhase3SpeedMonitorAggregatesCrossInboundSamples(t *testing.T) {
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := &stubRLStore{
		rules: []Rule{
			{
				ID: 1, Scope: ScopeGlobal, Mode: ModeBurst,
				ThresholdMbps: 100, WindowSeconds: 60, BurstCount: 2,
				LimitMbps: 10, DurationSeconds: 120, CooldownSeconds: 30, Enabled: true,
			},
		},
		user:  UserLimitOverride{UserPackageID: 1, PackageID: 1, Username: "alice", CredentialEmail: "p1-alice", Status: "active"},
		pkg:   PackageLimitDefaults{PackageID: 1},
		nodes: []ServerNodeLimit{{ServerID: 1, SpeedOverrideMbps: -1}},
	}
	svc := NewService(store, nil, WithClock(func() time.Time { return now }))

	// Two inbound sub-streams for p1-alice in the SAME window: 60 Mbps + 60 Mbps = 120 Mbps (> 100 Mbps),
	// but MUST count as only 1 burst hit (not 2!), so BurstCount=2 must NOT trigger yet.
	audits, err := svc.EvaluateSpeedReport(context.Background(), SpeedReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		Samples: []UserSpeedSample{
			{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(60)},
			{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(60)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 0 {
		t.Fatalf("expected 1 aggregated burst hit (no trigger yet), got %d audits", len(audits))
	}

	// Second window with combined 120 Mbps (60 + 60) reaches BurstCount=2 -> triggers!
	now = now.Add(15 * time.Second)
	audits, err = svc.EvaluateSpeedReport(context.Background(), SpeedReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		Samples: []UserSpeedSample{
			{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(60)},
			{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(60)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 1 || audits[0].Action != AuditApplied {
		t.Fatalf("expected 1 applied audit on 2nd aggregated burst hit, got %+v", audits)
	}
}
