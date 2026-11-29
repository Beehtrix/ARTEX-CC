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

// wrapupReadTimeout bounds the read a tool result waits on.
const wrapupReadTimeout = 2 * time.Second

// wrapupCache holds the active engagement's wrap-up level for wrapupTTL, so
// a burst of tool calls costs one query.
type wrapupCache struct {
	store  tools.Store
	active func() int64
	ttl    time.Duration
	now    func() time.Time

	mu            sync.Mutex
	explorationID int64
	fetched       time.Time
	level         string
}

func newWrapupCache(store tools.Store, active func() int64) *wrapupCache {
	return &wrapupCache{store: store, active: active, ttl: wrapupTTL, now: time.Now}
}

// current returns the wrap-up level agents should see now. A failed read is
// not cached: it keeps the last level read for this engagement, or none,
// and the next call reads again. The read ignores the request's
// cancellation so a client hanging up cannot poison the cache.
func (c *wrapupCache) current(ctx context.Context) string {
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
	if c.explorationID != explorationID {
		c.explorationID, c.level, c.fetched = explorationID, "", time.Time{}
	}
	if c.level != "" && now.Sub(c.fetched) < c.ttl {
		return c.level
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wrapupReadTimeout)
	defer cancel()
	w, err := tools.CurrentWrapup(readCtx, c.store, explorationID)
	if err != nil {
		slog.Warn("reading wrap-up state failed", "err", err)
		if c.level == "" {
			return tools.WrapupNone
		}
		return c.level
	}
	c.level, c.fetched = w.Level, now
	return c.level
}

func (c *wrapupCache) invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.fetched = time.Time{}
	c.mu.Unlock()
}

// InvalidateWrapup makes the next tool result reread the wrap-up state, for
// a change made outside this server's tools, such as the web UI's.
func (s *Server) InvalidateWrapup() { s.wrapup.invalidate() }

// changesWrapup names the tools after which this process's cache is stale.
func changesWrapup(name string) bool {
	return name == "request_wrapup" || name == "clear_wrapup"
}
