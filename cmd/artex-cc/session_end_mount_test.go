package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/identity"
	"github.com/SREsAreHumanToo/ARTEX-CC/mcpserver"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

type releaseRecorder struct {
	tools.Store
	mu       sync.Mutex
	released []string
}

func (r *releaseRecorder) ReleaseHolderClaims(_ context.Context, holder string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released = append(r.released, holder)
	return 0, nil
}

func (r *releaseRecorder) holders() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.released)
}

func TestSessionDeleteReleasesOnBothHTTPPaths(t *testing.T) {
	signer, err := identity.NewSigner(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	webStore, listenStore := &releaseRecorder{}, &releaseRecorder{}
	web := mcpserver.New(holderRegistry(), mcpserver.WithEngagement(webStore, 0, 0))
	ts := httptest.NewServer(webMCPHandler(web, mountToken, signer))
	t.Cleanup(ts.Close)
	addr := serveListen(t, mcpserver.New(holderRegistry(), mcpserver.WithEngagement(listenStore, 0, 0)), signer, mountToken)

	for name, p := range map[string]struct {
		url   string
		store *releaseRecorder
	}{
		"web":    {ts.URL + "/mcp", webStore},
		"listen": {"http://" + addr + "/mcp", listenStore},
	} {
		t.Run(name, func(t *testing.T) {
			resp, sid := legacyHolder(t, p.url, authed(), "")
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			req, err := http.NewRequest(http.MethodDelete, p.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header = authed("Mcp-Session-Id", sid)
			del, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			del.Body.Close()
			if del.StatusCode != http.StatusOK {
				t.Fatalf("DELETE: HTTP %d", del.StatusCode)
			}
			if got := p.store.holders(); !slices.Equal(got, []string{sid}) {
				t.Errorf("released %v, want the ended session", got)
			}
		})
	}
}
