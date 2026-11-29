package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

// Alerts are SSE events that need the operator's attention rather than just
// a refetch. They share the {"type", "data"} envelope of every other event,
// so a persistent alert feed can store and replay them unchanged.
const (
	EventClaimsReleased             = "claims_released"
	EventChangeUnownedOverThreshold = "change_unowned_over_threshold"
)

// Reasons a holder's intent claims were released before their lease ran out.
const (
	ReleaseExited       = "exited"
	ReleaseStuck        = "stuck"
	ReleaseSessionEnded = "session_ended"
)

type Alert struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type ClaimsReleased struct {
	Holder         string `json:"holder"`
	Count          int64  `json:"count"`
	Reason         string `json:"reason"`
	ConversationID string `json:"conversation_id,omitempty"`
}

func (r ClaimsReleased) Alert() Alert { return Alert{Type: EventClaimsReleased, Data: r} }

type ChangeUnownedOverThreshold struct {
	ChangeID         int64     `json:"change_id"`
	Target           string    `json:"target"`
	Resource         string    `json:"resource"`
	IntentID         int64     `json:"intent_id,omitempty"`
	Unowned          string    `json:"unowned"`
	UnownedSince     time.Time `json:"unowned_since"`
	ThresholdMinutes int       `json:"threshold_minutes"`
}

func (c ChangeUnownedOverThreshold) Alert() Alert {
	return Alert{Type: EventChangeUnownedOverThreshold, Data: c}
}

// Encode returns the alert as an SSE payload, for relaying to web UI
// processes through the store's change notifications.
func (al Alert) Encode() (json.RawMessage, error) {
	return json.Marshal(al)
}

func (a *API) NotifyAlert(al Alert) {
	a.Broadcast(al.Type, al.Data)
}

// RelayAlert broadcasts a claims_released alert another process encoded.
// It is rebuilt from its fields rather than passed through, and other types
// are dropped: change_unowned_over_threshold comes only from the local watch.
func (a *API) RelayAlert(raw json.RawMessage) {
	var al struct {
		Type string         `json:"type"`
		Data ClaimsReleased `json:"data"`
	}
	if json.Unmarshal(raw, &al) != nil || al.Type != EventClaimsReleased {
		return
	}
	if r := al.Data; r.Holder != "" && r.Count > 0 && r.Reason != "" {
		a.NotifyAlert(r.Alert())
	}
}

// unownedCheckInterval is how often the web server looks for unrestored
// changes that went unowned past tools.UnownedChangeThreshold, which is in
// whole minutes.
const unownedCheckInterval = time.Minute

// unownedAlerts remembers which changes are over the threshold, so each
// crossing alerts once. A change is keyed by ID alone, since the start of its
// window can move while it stays over, for one thing when the row of a closed
// intent is updated.
type unownedAlerts struct {
	mu      sync.Mutex
	seen    map[int64]bool
	failing bool
}

// WatchUnownedChanges alerts when an unrestored change goes unowned past the
// threshold, until ctx is done. Changes already over it at startup are not
// announced, since no browser is connected yet to see them; the Dashboard
// banner lists them. Each web server process runs its own watch for its own
// SSE clients, so a crossing alerts each connected browser once.
func (a *API) WatchUnownedChanges(ctx context.Context) {
	ticker := time.NewTicker(unownedCheckInterval)
	defer ticker.Stop()
	a.checkUnownedChanges(ctx, false)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.checkUnownedChanges(ctx, true)
		}
	}
}

func (a *API) checkUnownedChanges(ctx context.Context, announce bool) {
	changes, err := a.store.ListTargetChanges(ctx, a.explorationID, true)
	u := &a.unowned
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil && !u.failing {
			slog.Warn("checking unowned target changes", "err", err)
		}
		u.failing = true
		return
	}
	if u.failing {
		slog.Info("checking unowned target changes recovered")
		u.failing = false
	}
	over := map[int64]bool{}
	for _, c := range changes {
		if c.UnownedSince == nil || c.UnownedFor() < tools.UnownedChangeThreshold {
			continue
		}
		over[c.ID] = true
		if u.seen[c.ID] || !announce {
			continue
		}
		a.NotifyAlert(ChangeUnownedOverThreshold{
			ChangeID:         c.ID,
			Target:           c.Target,
			Resource:         c.Resource,
			IntentID:         c.IntentID,
			Unowned:          c.Unowned,
			UnownedSince:     c.UnownedSince.UTC(),
			ThresholdMinutes: int(tools.UnownedChangeThreshold.Minutes()),
		}.Alert())
	}
	u.seen = over
}
