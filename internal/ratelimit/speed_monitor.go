package ratelimit

import (
	"sort"
	"sync"
	"time"
)

type stateKey struct {
	userPackageID int64
	mode          string
}

type ruleState struct {
	aboveSince   time.Time
	lastSampleAt time.Time
	burstHits    []time.Time
}

// speedMonitor is the concurrent-safe in-memory state machine for sustained and burst auto-limiting.
type speedMonitor struct {
	mu       sync.Mutex
	states   map[stateKey]*ruleState
	active   map[int64]*ActiveTempLimit
	cooldown map[int64]time.Time
}

func newSpeedMonitor() *speedMonitor {
	return &speedMonitor{
		states:   make(map[stateKey]*ruleState),
		active:   make(map[int64]*ActiveTempLimit),
		cooldown: make(map[int64]time.Time),
	}
}

func (m *speedMonitor) getActive(userPackageID int64, now time.Time) *ActiveTempLimit {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.active[userPackageID]
	if !ok || !now.Before(t.ExpiresAt) {
		return nil
	}
	cp := *t
	cp.ServerIDs = append([]int64(nil), t.ServerIDs...)
	return &cp
}

func (m *speedMonitor) listActive(now time.Time) []ActiveTempLimit {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ActiveTempLimit, 0, len(m.active))
	for _, t := range m.active {
		if now.Before(t.ExpiresAt) {
			cp := *t
			cp.ServerIDs = append([]int64(nil), t.ServerIDs...)
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UserPackageID < out[j].UserPackageID })
	return out
}

func (m *speedMonitor) popExpired(now time.Time) []ActiveTempLimit {
	m.mu.Lock()
	defer m.mu.Unlock()
	var expired []ActiveTempLimit
	for id, t := range m.active {
		if !now.Before(t.ExpiresAt) {
			cp := *t
			cp.ServerIDs = append([]int64(nil), t.ServerIDs...)
			expired = append(expired, cp)
			delete(m.active, id)
			if t.CooldownSeconds > 0 {
				m.cooldown[id] = now.Add(time.Duration(t.CooldownSeconds) * time.Second)
			}
			delete(m.states, stateKey{userPackageID: id, mode: ModeSustained})
			delete(m.states, stateKey{userPackageID: id, mode: ModeBurst})
		}
	}
	sort.Slice(expired, func(i, j int) bool { return expired[i].UserPackageID < expired[j].UserPackageID })
	return expired
}

func (m *speedMonitor) release(userPackageID int64, now time.Time) *ActiveTempLimit {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.active[userPackageID]
	if !ok {
		return nil
	}
	cp := *t
	cp.ServerIDs = append([]int64(nil), t.ServerIDs...)
	delete(m.active, userPackageID)
	if t.CooldownSeconds > 0 {
		m.cooldown[userPackageID] = now.Add(time.Duration(t.CooldownSeconds) * time.Second)
	}
	delete(m.states, stateKey{userPackageID: userPackageID, mode: ModeSustained})
	delete(m.states, stateKey{userPackageID: userPackageID, mode: ModeBurst})
	return &cp
}

func (m *speedMonitor) evaluate(
	user UserLimitOverride,
	nodes []ServerNodeLimit,
	rules []Rule,
	observedMbps float64,
	winStart, winEnd, now time.Time,
) *ActiveTempLimit {
	m.mu.Lock()
	defer m.mu.Unlock()

	if existing, ok := m.active[user.UserPackageID]; ok && now.Before(existing.ExpiresAt) {
		return nil
	}
	if cd, ok := m.cooldown[user.UserPackageID]; ok && now.Before(cd) {
		return nil
	}

	var triggered *ActiveTempLimit
	for _, rule := range rules {
		key := stateKey{userPackageID: user.UserPackageID, mode: rule.Mode}
		st, ok := m.states[key]
		if !ok {
			st = &ruleState{}
			m.states[key] = st
		}

		switch rule.Mode {
		case ModeSustained:
			if observedMbps > rule.ThresholdMbps {
				maxGap := time.Duration(rule.SustainSeconds) * time.Second
				if maxGap < 30*time.Second {
					maxGap = 30 * time.Second
				}
				if st.aboveSince.IsZero() || (!st.lastSampleAt.IsZero() && winStart.Sub(st.lastSampleAt) > maxGap) {
					st.aboveSince = winStart
				}
				st.lastSampleAt = winEnd
				if winEnd.Sub(st.aboveSince) >= time.Duration(rule.SustainSeconds)*time.Second {
					triggered = buildTempLimit(user, nodes, rule, observedMbps, now)
					st.aboveSince = time.Time{}
					st.lastSampleAt = time.Time{}
				}
			} else {
				// Dropped below threshold before reaching sustain_seconds: reset accumulator.
				st.aboveSince = time.Time{}
				st.lastSampleAt = time.Time{}
			}
		case ModeBurst:
			cutoff := winEnd.Add(-time.Duration(rule.WindowSeconds) * time.Second)
			pruned := st.burstHits[:0]
			for _, ts := range st.burstHits {
				if !ts.Before(cutoff) {
					pruned = append(pruned, ts)
				}
			}
			st.burstHits = pruned
			if observedMbps > rule.ThresholdMbps {
				st.burstHits = append(st.burstHits, winEnd)
				if len(st.burstHits) >= rule.BurstCount {
					triggered = buildTempLimit(user, nodes, rule, observedMbps, now)
					st.burstHits = nil
				}
			}
		}

		if triggered != nil {
			m.active[user.UserPackageID] = triggered
			delete(m.states, stateKey{userPackageID: user.UserPackageID, mode: ModeSustained})
			delete(m.states, stateKey{userPackageID: user.UserPackageID, mode: ModeBurst})
			cp := *triggered
			cp.ServerIDs = append([]int64(nil), triggered.ServerIDs...)
			return &cp
		}
	}
	return nil
}

func buildTempLimit(user UserLimitOverride, nodes []ServerNodeLimit, rule Rule, observedMbps float64, now time.Time) *ActiveTempLimit {
	return &ActiveTempLimit{
		UserPackageID:   user.UserPackageID,
		PackageID:       user.PackageID,
		Username:        user.Username,
		CredentialEmail: user.CredentialEmail,
		RuleID:          rule.ID,
		TriggerMode:     rule.Mode,
		ObservedMbps:    observedMbps,
		LimitMbps:       rule.LimitMbps,
		DurationSeconds: rule.DurationSeconds,
		CooldownSeconds: rule.CooldownSeconds,
		StartedAt:       now,
		ExpiresAt:       now.Add(time.Duration(rule.DurationSeconds) * time.Second),
		ServerIDs:       extractServerIDs(nodes),
	}
}
