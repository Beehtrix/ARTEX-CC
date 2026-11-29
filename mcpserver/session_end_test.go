package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

type releaseRecorder struct {
	tools.Store
	mu       sync.Mutex
	released []string
	claims   int64
}

func (r *releaseRecorder) ReleaseHolderClaims(_ context.Context, holder string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released = append(r.released, holder)
	return r.claims, nil
}

func (r *releaseRecorder) holders() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.released)
}

const stdioInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}` + "\n"

func TestStdioEOFReleasesClaims(t *testing.T) {
	t.Parallel()
	st := &releaseRecorder{}
	srv := New(tools.NewRegistry(), WithEngagement(st, 0, 0))
	if err := srv.serveStdio(context.Background(), strings.NewReader(stdioInitialize), io.Discard); err != nil {
		t.Fatalf("serveStdio: %v", err)
	}
	if got := st.holders(); !slices.Equal(got, []string{stdioSessionID}) {
		t.Errorf("released %v, want the stdio session", got)
	}
}

func TestStdioShutdownKeepsClaims(t *testing.T) {
	t.Parallel()
	st := &releaseRecorder{}
	srv := New(tools.NewRegistry(), WithEngagement(st, 0, 0))
	in, w := io.Pipe()
	t.Cleanup(func() { w.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.serveStdio(ctx, in, io.Discard) }()
	if _, err := io.WriteString(w, stdioInitialize); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("serveStdio did not return after cancel")
	}
	if got := st.holders(); len(got) != 0 {
		t.Errorf("shutdown released %v", got)
	}
}

func TestOnlyADeleteEndsASession(t *testing.T) {
	t.Parallel()
	st := &releaseRecorder{}
	srv := New(tools.NewRegistry(), WithEngagement(st, 0, 0))
	h := srv.ReleaseOnSessionEnd(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.sessions.Remove(r.Header.Get("Mcp-Session-Id"))
		w.WriteHeader(http.StatusOK)
	}))
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		srv.sessions.GetOrCreate("sess-" + method)
		req := httptest.NewRequest(method, "/mcp", nil)
		req.Header.Set("Mcp-Session-Id", "sess-"+method)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	if got := st.holders(); !slices.Equal(got, []string{"sess-DELETE"}) {
		t.Errorf("released %v, want only the DELETE's session", got)
	}
}

func TestSessionEndNotifiesOnlyWhenItReleased(t *testing.T) {
	t.Parallel()
	for _, claims := range []int64{0, 2} {
		st := &releaseRecorder{claims: claims}
		var mu sync.Mutex
		var notified []string
		srv := New(tools.NewRegistry(), WithEngagement(st, 0, 0), WithNotifier(func(name string, _ json.RawMessage) {
			mu.Lock()
			defer mu.Unlock()
			notified = append(notified, name)
		}))
		srv.releaseEndedSession("sess-a", nil)
		mu.Lock()
		got := slices.Clone(notified)
		mu.Unlock()
		if want := map[int64][]string{0: nil, 2: {"release_intent"}}[claims]; !slices.Equal(got, want) {
			t.Errorf("%d released: notified %v, want %v", claims, got, want)
		}
	}
}

func TestSessionEndReportsEachReleasingHolder(t *testing.T) {
	t.Parallel()
	for _, claims := range []int64{0, 2} {
		st := &releaseRecorder{claims: claims}
		var mu sync.Mutex
		var reported []string
		srv := New(tools.NewRegistry(), WithEngagement(st, 0, 0), WithReleaseNotifier(func(holder string, n int64) {
			mu.Lock()
			defer mu.Unlock()
			if n != claims {
				t.Errorf("reported %d claims, want %d", n, claims)
			}
			reported = append(reported, holder)
		}))
		srv.releaseEndedSession("sess-a", []string{"qa-bob"})
		mu.Lock()
		got := slices.Clone(reported)
		mu.Unlock()
		want := []string{tools.OwnerLabel("sess-a"), tools.OwnerLabel(tools.IdentityHolder("qa-bob"))}
		if claims == 0 {
			want = nil
		}
		if !slices.Equal(got, want) {
			t.Errorf("%d released: reported %v, want %v", claims, got, want)
		}
	}
}
