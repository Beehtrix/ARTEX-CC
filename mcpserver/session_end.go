package mcpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
	"github.com/mark3labs/mcp-go/server"
)

// noteIdentity records the verified identity a tool call was made under, on
// its session or, without one, as a sessionless client.
func (s *Server) noteIdentity(ctx context.Context) {
	name := tools.IdentityName(ctx)
	if name == "" {
		return
	}
	id := callerSessionID(ctx)
	if id == "" {
		s.sessionless.touch(name)
		return
	}
	if sess := s.sessions.Get(id); sess != nil {
		sess.addIdentity(name)
	}
}

// ReleaseOnSessionEnd wraps the MCP HTTP transport so that a client's DELETE
// of its session, the protocol's explicit end, releases that session's
// intent claims once the transport has ended it. A session that only goes
// idle or drops its connection keeps its claims until their lease lapses.
func (s *Server) ReleaseOnSessionEnd(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(server.HeaderKeySessionID)
		var sess *Session
		if r.Method == http.MethodDelete && id != "" {
			sess = s.sessions.Get(id)
		}
		if sess == nil {
			next.ServeHTTP(w, r)
			return
		}
		names := sess.identityNames()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.status == http.StatusOK && s.sessions.Get(id) == nil {
			s.releaseEndedSession(id, names)
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// releaseEndedSession ends the live claims of a session that ended
// explicitly, as if their lease had run out. Claims held under an identity
// the session used follow that identity across reconnects, so they are left
// alone while another live session, or a sessionless client within the
// lease, still uses it. Both are known only to this process, and proxy
// traffic, which renews claims without an MCP request, does not count.
func (s *Server) releaseEndedSession(id string, identities []string) {
	if s.store == nil {
		return
	}
	holders := []string{id}
	recent := map[string]bool{}
	for _, seen := range s.sessionless.active(time.Now().Add(-tools.IntentLease)) {
		recent[seen.Name] = true
	}
	for _, name := range identities {
		if !recent[name] && !s.sessions.usesIdentity(name) {
			holders = append(holders, tools.IdentityHolder(name))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var released int64
	for _, holder := range holders {
		n, err := s.store.ReleaseHolderClaims(ctx, holder)
		switch {
		case err != nil:
			slog.Warn("releasing intent claims of an ended session", "holder", tools.OwnerLabel(holder), "err", err)
		case n > 0:
			slog.Info("released intent claims of an ended session", "holder", tools.OwnerLabel(holder), "claims", n)
			released += n
			if s.onRelease != nil {
				s.onRelease(tools.OwnerLabel(holder), n)
			}
		}
	}
	// Notified as release_intent, the tool with the same effect, so the web
	// UI and other processes refresh the graph as they would for that call.
	if released > 0 && s.notifier != nil {
		s.notifier("release_intent", json.RawMessage(`{}`))
	}
}
