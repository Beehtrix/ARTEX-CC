package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/api"
	"github.com/SREsAreHumanToo/ARTEX-CC/store"
)

// alertRelay shows operator alerts to this process's web UI, when it has
// one, and publishes them to the web UI of every other process on the store.
type alertRelay struct {
	web        *api.API
	origin     string
	engagement func() (taskID, explorationID int64)
	publish    func(context.Context, store.Change) error
}

func (r alertRelay) notify(al api.Alert) {
	if r.web != nil {
		r.web.NotifyAlert(al)
	}
	r.publishAlert(al)
}

func (r alertRelay) publishAlert(al api.Alert) {
	raw, err := al.Encode()
	if err != nil {
		return
	}
	taskID, expID := r.engagement()
	c := store.NewChange(r.origin, al.Type, taskID, expID, nil)
	c.Alert = raw
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := r.publish(ctx, c); err != nil {
		slog.Warn("publishing alert failed", "type", al.Type, "err", err)
	}
}

// sessionReleased alerts that an ended session released holder's claims. A
// chat conversation's identity label is chat/<conversation id>, possibly
// followed by an owner suffix.
func (r alertRelay) sessionReleased(holder string, claims int64) {
	ev := api.ClaimsReleased{Holder: holder, Count: claims, Reason: api.ReleaseSessionEnded}
	if rest, ok := strings.CutPrefix(holder, "chat/"); ok {
		ev.ConversationID, _, _ = strings.Cut(rest, "/")
	}
	r.notify(ev.Alert())
}

// handleRemoteChange applies a change notification from another process to
// the web UI.
func handleRemoteChange(web *api.API, c store.Change) {
	if len(c.Alert) > 0 {
		web.RelayAlert(c.Alert)
		return
	}
	web.NotifyChange(c.Tool)
}

// watchesUnowned reports whether serve runs the unowned change watch: only
// a process that serves the web UI over HTTP has SSE clients to alert.
func watchesUnowned(web *api.API, stdio bool) bool {
	return web != nil && !stdio
}
