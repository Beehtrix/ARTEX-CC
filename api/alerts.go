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

// RelayAlert broadcasts an alert another process encoded, if it is one this
// version knows.
func (a *API) RelayAlert(raw json.RawMessage) {
	var al struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &al) != nil {
		return
	}
	switch al.Type {
	case EventClaimsReleased, EventChangeUnownedOverThreshold:
		a.hub.Publish(globalTopic, raw)
	}
}

// unownedCheckInterval is how often the web server looks for unrestored
// changes that went unowned past tools.UnownedChangeThreshold, which is in
// whole minutes.
const unownedCheckInterval = time.Minute

// unownedAlerts remembers which unowned windows were already announced, by
// change ID and the start of the window, so each crossing alerts once.
type unownedAlerts struct {
	mu   sync.Mutex
	seen map[int64]time.Time
}

// WatchUnownedChanges alerts when an unrestored change goes unowned past the
// threshold, until ctx is done. Each web server process runs its own watch
// for its own SSE clients, so a crossing alerts each connected browser once.
func (a *API) WatchUnownedChanges(ctx context.Context) {
	ticker := time.NewTicker(unownedCheckInterval)
	defer ticker.Stop()
	for {
		a.checkUnownedChanges(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) checkUnownedChanges(ctx context.Context) {
	changes, err := a.store.ListTargetChanges(ctx, a.explorationID, true)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("checking unowned target changes", "err", err)
		}
		return
	}
	u := &a.unowned
	u.mu.Lock()
	defer u.mu.Unlock()
	over := map[int64]time.Time{}
	for _, c := range changes {
		if c.RestoredAt != nil || c.UnownedSince == nil || c.UnownedFor() < tools.UnownedChangeThreshold {
			continue
		}
		since := *c.UnownedSince
		over[c.ID] = since
		if prev, ok := u.seen[c.ID]; ok && prev.Equal(since) {
			continue
		}
		a.NotifyAlert(ChangeUnownedOverThreshold{
			ChangeID:         c.ID,
			Target:           c.Target,
			Resource:         c.Resource,
			IntentID:         c.IntentID,
			Unowned:          c.Unowned,
			UnownedSince:     since.UTC(),
			ThresholdMinutes: int(tools.UnownedChangeThreshold.Minutes()),
		}.Alert())
	}
	u.seen = over
}
