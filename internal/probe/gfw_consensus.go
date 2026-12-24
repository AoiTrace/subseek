package probe

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// GFWConsensus evaluates multi-source node reachability checks with quorum consensus
// and cooldown debouncing before flipping state or publishing block/recovery announcements.
type GFWConsensus struct {
	mu        sync.Mutex
	store     *Store
	announcer AnnouncementPublisher
	cooldown  time.Duration
}

// NewGFWConsensus builds a consensus state machine backed by store and optional announcer.
func NewGFWConsensus(store *Store, announcer AnnouncementPublisher, cooldown time.Duration) *GFWConsensus {
	if cooldown <= 0 {
		cooldown = DefaultGFWCooldown
	}
	return &GFWConsensus{
		store:     store,
		announcer: announcer,
		cooldown:  cooldown,
	}
}

// Evaluate applies one batch of GFWCheckResult reported by sourceID and returns any emitted events.
// Quorum rule:
//   - Transition normal -> blocked when distinct blockedSources >= minSources.
//   - Transition blocked -> normal when distinct reachableSources >= minSources AND blockedSources < minSources.
//   - Cooldown debouncing suppresses repeated state flip announcements inside cooldown window.
func (g *GFWConsensus) Evaluate(
	ctx context.Context,
	sourceID string,
	serverID int64,
	serverName string,
	checks []GFWCheckResult,
	settings PortalSettings,
	now time.Time,
) ([]GFWEventRecord, error) {
	if len(checks) == 0 {
		return nil, nil
	}
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		sourceID = "default"
	}
	minSources := settings.GFWConsensusMinSources
	if minSources < 1 {
		minSources = 1
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	var emitted []GFWEventRecord
	now = now.UTC()
	staleCutoff := now.Add(-2 * time.Hour)
	if staleWindow := g.cooldown * 4; staleWindow > 2*time.Hour {
		staleCutoff = now.Add(-staleWindow)
	}

	for _, chk := range checks {
		nodeKey := strings.TrimSpace(chk.NodeKey)
		if nodeKey == "" {
			continue
		}
		st, found, err := g.store.GetGFWState(ctx, nodeKey)
		if err != nil {
			return emitted, err
		}
		if !found {
			st = GFWStateRecord{
				NodeKey:    nodeKey,
				ServerID:   serverID,
				ServerName: serverName,
				State:      GFWStateNormal,
				Sources:    make(map[string]GFWSourceObservation),
			}
		}
		if serverID > 0 {
			st.ServerID = serverID
		}
		if strings.TrimSpace(serverName) != "" {
			st.ServerName = strings.TrimSpace(serverName)
		}
		if st.Sources == nil {
			st.Sources = make(map[string]GFWSourceObservation)
		}

		// Record observation from sourceID and drop stale source votes.
		st.Sources[sourceID] = GFWSourceObservation{
			Reachable: chk.Reachable,
			LatencyMs: chk.LatencyMs,
			Error:     strings.TrimSpace(chk.Error),
			CheckedAt: now,
		}
		for k, obs := range st.Sources {
			if !obs.CheckedAt.IsZero() && obs.CheckedAt.Before(staleCutoff) {
				delete(st.Sources, k)
			}
		}

		blocked, reachable := 0, 0
		summaryParts := make([]string, 0, len(st.Sources))
		sourceKeys := make([]string, 0, len(st.Sources))
		for k := range st.Sources {
			sourceKeys = append(sourceKeys, k)
		}
		sort.Strings(sourceKeys)
		for _, k := range sourceKeys {
			obs := st.Sources[k]
			if obs.Reachable {
				reachable++
				summaryParts = append(summaryParts, fmt.Sprintf("%s:ok(%dms)", k, obs.LatencyMs))
			} else {
				blocked++
				summaryParts = append(summaryParts, fmt.Sprintf("%s:blocked", k))
			}
		}
		st.BlockedSources = blocked
		st.ReachableSources = reachable
		st.TotalSources = len(st.Sources)
		st.UpdatedAt = now

		if blocked >= minSources {
			st.ConsecutiveBlocks++
			st.ConsecutiveOK = 0
		} else if reachable >= minSources && blocked < minSources {
			st.ConsecutiveOK++
			st.ConsecutiveBlocks = 0
		}

		prevState := st.State
		targetState := prevState
		action := ""
		if prevState == GFWStateNormal && blocked >= minSources {
			targetState = GFWStateBlocked
			action = "blocked"
		} else if prevState == GFWStateBlocked && reachable >= minSources && blocked < minSources {
			targetState = GFWStateNormal
			action = "recovered"
		}

		// Debounce rapid flip-flopping inside cooldown window.
		inCooldown := st.LastTransitionAt != nil && now.Sub(*st.LastTransitionAt) < g.cooldown
		if action != "" && inCooldown {
			// Keep previous stable state during cooldown window to suppress flap spam.
			if err := g.store.UpsertGFWState(ctx, st); err != nil {
				return emitted, err
			}
			continue
		}

		if action != "" {
			st.State = targetState
			t := now
			st.LastTransitionAt = &t
			summary := strings.Join(summaryParts, ", ")
			detail := formatGFWDetail(nodeKey, st.ServerName, action, blocked, reachable, minSources, summary)

			announced := false
			if settings.GFWAutoAnnounce && g.announcer != nil {
				annEvt := GFWAnnouncementEvent{
					NodeKey:        nodeKey,
					ServerID:       st.ServerID,
					ServerName:     st.ServerName,
					PreviousState:  prevState,
					NewState:       targetState,
					Action:         action,
					BlockedSources: blocked,
					ReachSources:   reachable,
					MinSources:     minSources,
					SourcesSummary: summary,
					Detail:         detail,
					OccurredAt:     now,
				}
				if pubErr := g.announcer.PublishGFWEvent(ctx, annEvt); pubErr == nil {
					announced = true
					ta := now
					st.LastAnnouncedAt = &ta
				}
			}

			if err := g.store.UpsertGFWState(ctx, st); err != nil {
				return emitted, err
			}
			evt := GFWEventRecord{
				NodeKey:        nodeKey,
				ServerID:       st.ServerID,
				ServerName:     st.ServerName,
				PreviousState:  prevState,
				NewState:       targetState,
				Action:         action,
				BlockedSources: blocked,
				ReachSources:   reachable,
				SourcesSummary: summary,
				Detail:         detail,
				Announced:      announced,
				OccurredAt:     now,
			}
			if id, err := g.store.InsertGFWEvent(ctx, evt); err == nil {
				evt.ID = id
			}
			emitted = append(emitted, evt)
			continue
		}

		if err := g.store.UpsertGFWState(ctx, st); err != nil {
			return emitted, err
		}
	}

	return emitted, nil
}

func formatGFWDetail(nodeKey, serverName, action string, blocked, reachable, minSources int, summary string) string {
	display := nodeKey
	if strings.TrimSpace(serverName) != "" {
		display = fmt.Sprintf("%s (%s)", serverName, nodeKey)
	}
	if action == "blocked" {
		return fmt.Sprintf("节点 %s 经多源共识判定异常/可能被墙（不可达源 %d/%d，阈值 %d）：%s", display, blocked, blocked+reachable, minSources, summary)
	}
	return fmt.Sprintf("节点 %s 已恢复连通（可达源 %d/%d，阈值 %d）：%s", display, reachable, blocked+reachable, minSources, summary)
}
