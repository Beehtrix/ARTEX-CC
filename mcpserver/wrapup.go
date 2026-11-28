package mcpserver

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

// wrapupTTL bounds how stale the wrap-up notice can be. The state lives in
// the database because stdio runs one server process per session.
const wrapupTTL = 5 * time.Second

// wrapupCache holds the active engagement's wrap-up state for wrapupTTL, so
// a burst of tool calls costs one query.
type wrapupCache struct {
	store  tools.Store
	active func() int64
	ttl    time.Duration
	now    func() time.Time

	mu            sync.Mutex
	explorationID int64
	fetched       time.Time
	state         *tools.Wrapup
}

func newWrapupCache(store tools.Store, active func() int64) *wrapupCache {
	return &wrapupCache{store: store, active: active, ttl: wrapupTTL, now: time.Now}
}

// level returns the wrap-up level agents should see now. A failed read
// counts as none until the next refresh, so a database hiccup never blocks
// tool results.
func (c *wrapupCache) level(ctx context.Context) string {
	if c == nil {
		return tools.WrapupNone
	}
	explorationID := c.active()
	if explorationID <= 0 {
		return tools.WrapupNone
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.state == nil || c.explorationID != explorationID || now.Sub(c.fetched) >= c.ttl {
		w, err := tools.CurrentWrapup(ctx, c.store, explorationID)
		if err != nil {
			slog.Warn("reading wrap-up state failed", "err", err)
			w = &tools.Wrapup{Level: tools.WrapupNone}
		}
		c.state, c.explorationID, c.fetched = w, explorationID, now
	}
	return c.state.Level
}

func (c *wrapupCache) invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.state = nil
	c.mu.Unlock()
}

// changesWrapup names the tools after which this process's cache is stale.
func changesWrapup(name string) bool {
	return name == "request_wrapup" || name == "clear_wrapup"
}
