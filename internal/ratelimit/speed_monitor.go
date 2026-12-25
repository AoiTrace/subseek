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
	mu             sync.Mutex
	states         map[stateKey]*ruleState
	active         map[int64]*ActiveTempLimit
	cooldown       map[int64]time.Time
	lastReleasedAt map[int64]time.Time
}

func newSpeedMonitor() *speedMonitor {
	return &speedMonitor{
		states:         make(map[stateKey]*ruleState),
		active:         make(map[int64]*ActiveTempLimit),
		cooldown:       make(map[int64]time.Time),
		lastReleasedAt: make(map[int64]time.Time),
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

type ruleStatePatch struct {
	key           stateKey
	deleteState   bool
	aboveSince    time.Time
	lastSampleAt  time.Time
	addedBurstHit *time.Time
	windowCutoff  time.Time
	clearBurst    bool
}

type monitorPatch struct {
	userPackageID int64
	computedAt    time.Time
	triggered     *ActiveTempLimit
	stateUpdates  []ruleStatePatch
}

func (m *speedMonitor) recordReleasedLocked(id int64, now time.Time) {
	if prev, ok := m.lastReleasedAt[id]; !ok || now.After(prev) {
		m.lastReleasedAt[id] = now
	}
}

func (m *speedMonitor) peekExpired(now time.Time) []ActiveTempLimit {
	m.mu.Lock()
	defer m.mu.Unlock()
	var expired []ActiveTempLimit
	for _, t := range m.active {
		if !now.Before(t.ExpiresAt) {
			cp := *t
			cp.ServerIDs = append([]int64(nil), t.ServerIDs...)
			expired = append(expired, cp)
		}
	}
	sort.Slice(expired, func(i, j int) bool { return expired[i].UserPackageID < expired[j].UserPackageID })
	return expired
}

func (m *speedMonitor) applyExpired(ids []int64, now time.Time) {
	if len(ids) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		t, ok := m.active[id]
		if !ok || now.Before(t.ExpiresAt) {
			continue
		}
		delete(m.active, id)
		m.recordReleasedLocked(id, now)
		if t.CooldownSeconds > 0 {
			m.cooldown[id] = now.Add(time.Duration(t.CooldownSeconds) * time.Second)
		}
		delete(m.states, stateKey{userPackageID: id, mode: ModeSustained})
		delete(m.states, stateKey{userPackageID: id, mode: ModeBurst})
	}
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
			m.recordReleasedLocked(id, now)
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
	m.recordReleasedLocked(userPackageID, now)
	if t.CooldownSeconds > 0 {
		m.cooldown[userPackageID] = now.Add(time.Duration(t.CooldownSeconds) * time.Second)
	}
	delete(m.states, stateKey{userPackageID: userPackageID, mode: ModeSustained})
	delete(m.states, stateKey{userPackageID: userPackageID, mode: ModeBurst})
	return &cp
}

func (m *speedMonitor) evaluateDryRun(
	user UserLimitOverride,
	nodes []ServerNodeLimit,
	rules []Rule,
	observedMbps float64,
	winStart, winEnd, now time.Time,
) (*ActiveTempLimit, *monitorPatch) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if existing, ok := m.active[user.UserPackageID]; ok {
		if now.Before(existing.ExpiresAt) {
			return nil, nil
		}
		// CA1-R04: Inside a SQLite tx, SweepExpired defers applyExpired to OnTxCommit,
		// so enforce virtual cooldown immediately when an active limit has just expired.
		if existing.CooldownSeconds > 0 {
			virtualCD := now.Add(time.Duration(existing.CooldownSeconds) * time.Second)
			if now.Before(virtualCD) {
				return nil, nil
			}
		}
	}
	if cd, ok := m.cooldown[user.UserPackageID]; ok && now.Before(cd) {
		return nil, nil
	}

	patch := &monitorPatch{userPackageID: user.UserPackageID, computedAt: now}
	var triggered *ActiveTempLimit
	for _, rule := range rules {
		key := stateKey{userPackageID: user.UserPackageID, mode: rule.Mode}
		st := m.states[key]
		var (
			aboveSince   time.Time
			lastSampleAt time.Time
			prevHits     []time.Time
		)
		if st != nil {
			aboveSince = st.aboveSince
			lastSampleAt = st.lastSampleAt
			prevHits = st.burstHits
		}

		switch rule.Mode {
		case ModeSustained:
			if observedMbps > rule.ThresholdMbps {
				maxGap := time.Duration(rule.SustainSeconds) * time.Second
				if maxGap < 30*time.Second {
					maxGap = 30 * time.Second
				}
				if aboveSince.IsZero() || (!lastSampleAt.IsZero() && winStart.Sub(lastSampleAt) > maxGap) {
					aboveSince = winStart
				}
				lastSampleAt = winEnd
				if winEnd.Sub(aboveSince) >= time.Duration(rule.SustainSeconds)*time.Second {
					triggered = buildTempLimit(user, nodes, rule, observedMbps, now)
					aboveSince = time.Time{}
					lastSampleAt = time.Time{}
				}
			} else {
				// Dropped below threshold before reaching sustain_seconds: reset accumulator.
				aboveSince = time.Time{}
				lastSampleAt = time.Time{}
			}
			patch.stateUpdates = append(patch.stateUpdates, ruleStatePatch{
				key:          key,
				aboveSince:   aboveSince,
				lastSampleAt: lastSampleAt,
			})
		case ModeBurst:
			cutoff := winEnd.Add(-time.Duration(rule.WindowSeconds) * time.Second)
			nextHits := make([]time.Time, 0, len(prevHits)+1)
			for _, ts := range prevHits {
				if !ts.Before(cutoff) {
					nextHits = append(nextHits, ts)
				}
			}
			var addedHit *time.Time
			clearBurst := false
			if observedMbps > rule.ThresholdMbps {
				hit := winEnd
				addedHit = &hit
				nextHits = append(nextHits, winEnd)
				if len(nextHits) >= rule.BurstCount {
					triggered = buildTempLimit(user, nodes, rule, observedMbps, now)
					clearBurst = true
				}
			}
			patch.stateUpdates = append(patch.stateUpdates, ruleStatePatch{
				key:           key,
				addedBurstHit: addedHit,
				windowCutoff:  cutoff,
				clearBurst:    clearBurst,
			})
		}

		if triggered != nil {
			cp := *triggered
			cp.ServerIDs = append([]int64(nil), triggered.ServerIDs...)
			patch.triggered = &cp
			out := *triggered
			out.ServerIDs = append([]int64(nil), triggered.ServerIDs...)
			return &out, patch
		}
	}
	if len(patch.stateUpdates) == 0 {
		return nil, nil
	}
	return nil, patch
}

func (m *speedMonitor) applyPatch(patch *monitorPatch) {
	if patch == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	id := patch.userPackageID
	if rel, ok := m.lastReleasedAt[id]; ok && !patch.computedAt.IsZero() && !patch.computedAt.After(rel) {
		return
	}
	if cd, ok := m.cooldown[id]; ok && !patch.computedAt.IsZero() && patch.computedAt.Before(cd) {
		return
	}
	if ex, ok := m.active[id]; ok && !patch.computedAt.IsZero() && patch.computedAt.Before(ex.ExpiresAt) {
		return
	}
	if patch.triggered != nil {
		cp := *patch.triggered
		cp.ServerIDs = append([]int64(nil), patch.triggered.ServerIDs...)
		m.active[id] = &cp
		delete(m.states, stateKey{userPackageID: id, mode: ModeSustained})
		delete(m.states, stateKey{userPackageID: id, mode: ModeBurst})
		return
	}
	for _, upd := range patch.stateUpdates {
		if upd.deleteState {
			delete(m.states, upd.key)
			continue
		}
		st, ok := m.states[upd.key]
		if !ok {
			st = &ruleState{}
			m.states[upd.key] = st
		}
		if upd.key.mode == ModeSustained {
			if upd.aboveSince.IsZero() && upd.lastSampleAt.IsZero() {
				if st.lastSampleAt.IsZero() || patch.computedAt.IsZero() || !patch.computedAt.Before(st.lastSampleAt) {
					st.aboveSince = time.Time{}
					st.lastSampleAt = time.Time{}
				}
			} else {
				if st.aboveSince.IsZero() || upd.aboveSince.Before(st.aboveSince) {
					st.aboveSince = upd.aboveSince
				}
				if upd.lastSampleAt.After(st.lastSampleAt) {
					st.lastSampleAt = upd.lastSampleAt
				}
			}
		} else if upd.key.mode == ModeBurst {
			if upd.clearBurst {
				st.burstHits = nil
				continue
			}
			merged := make([]time.Time, 0, len(st.burstHits)+1)
			dup := false
			for _, ts := range st.burstHits {
				if !upd.windowCutoff.IsZero() && ts.Before(upd.windowCutoff) {
					continue
				}
				if upd.addedBurstHit != nil && ts.Equal(*upd.addedBurstHit) {
					dup = true
				}
				merged = append(merged, ts)
			}
			if upd.addedBurstHit != nil && !dup {
				merged = append(merged, *upd.addedBurstHit)
			}
			sort.Slice(merged, func(i, j int) bool { return merged[i].Before(merged[j]) })
			st.burstHits = merged
		}
	}
}

func (m *speedMonitor) evaluate(
	user UserLimitOverride,
	nodes []ServerNodeLimit,
	rules []Rule,
	observedMbps float64,
	winStart, winEnd, now time.Time,
) *ActiveTempLimit {
	triggered, patch := m.evaluateDryRun(user, nodes, rules, observedMbps, winStart, winEnd, now)
	m.applyPatch(patch)
	return triggered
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
