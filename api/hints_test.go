package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/store"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func TestHandleAddHint_PersistsActiveHint(t *testing.T) {
	dsn := os.Getenv("ARTEX_TEST_PG")
	if dsn == "" {
		t.Skip("ARTEX_TEST_PG not set")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	taskID, expID, err := s.CreateEngagement(ctx, "api-hint goal", "api-hint description")
	if err != nil {
		t.Fatal(err)
	}

	h := New(s, nil, taskID, expID).Handler()
	req := httptest.NewRequest(http.MethodPost, "/api/hints", strings.NewReader(`{"text":"check /admin"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: want 200, got %d: %s", rec.Code, rec.Body.String())
	}

	hints, err := s.ListNodes(ctx, expID, tools.KindHint, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hints) != 1 || hints[0].State != tools.StateHintActive || hints[0].Payload["text"] != "check /admin" {
		t.Fatalf("hints = %+v, want one active hint", hints)
	}
	if hints[0].Origin != tools.OriginWebUI {
		t.Errorf("origin = %q, want %q", hints[0].Origin, tools.OriginWebUI)
	}
}

func hintRequest(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandleAddHint_BadExpiry(t *testing.T) {
	h := newTestAPI(&mockStore{addNodeID: 1}).Handler()
	for _, exp := range []string{"soon", "2020-01-01T00:00:00Z"} {
		rec := hintRequest(h, http.MethodPost, "/api/hints", `{"text":"x","expires_at":"`+exp+`"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expires_at") {
			t.Errorf("expires_at %q: got %d %s, want 400", exp, rec.Code, rec.Body.String())
		}
	}
}

func TestHandleAddHint_NearExpiryIsNeverAServerError(t *testing.T) {
	h := newTestAPI(&mockStore{addNodeID: 1}).Handler()
	for range 50 {
		exp := time.Now().Add(time.Millisecond).UTC().Format(time.RFC3339Nano)
		rec := hintRequest(h, http.MethodPost, "/api/hints", `{"text":"x","expires_at":"`+exp+`"}`)
		if rec.Code != http.StatusOK && rec.Code != http.StatusBadRequest {
			t.Fatalf("expires_at %s: got %d %s, want 200 or 400", exp, rec.Code, rec.Body.String())
		}
	}
}

func TestHandleAddHint_Limits(t *testing.T) {
	h := newTestAPI(&mockStore{addNodeID: 1}).Handler()
	if rec := hintRequest(h, http.MethodPost, "/api/hints", `{"text":"`+strings.Repeat("a", 10_001)+`"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("oversized text: got %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := hintRequest(h, http.MethodPost, "/api/hints", `{"text":"`+strings.Repeat("a", 10_000)+`"}`); rec.Code != http.StatusOK {
		t.Errorf("text at the limit: got %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := hintRequest(h, http.MethodPost, "/api/hints", `{"text":"`+strings.Repeat("a", 2<<20)+`"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("body over the cap: got %d, want 400", rec.Code)
	}
}

func TestHandleListHints_Expired(t *testing.T) {
	h := newTestAPI(&mockStore{listHints: []tools.Hint{
		{Node: tools.Node{ID: 1, Kind: tools.KindHint, State: tools.StateHintActive}, Expired: true},
		{Node: tools.Node{ID: 2, Kind: tools.KindHint, State: tools.StateHintActive}},
	}}).Handler()
	rec := hintRequest(h, http.MethodGet, "/api/hints", "")
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 2 {
		t.Fatalf("GET /api/hints: %d %s", rec.Code, rec.Body.String())
	}
	if got[0]["expired"] != true || got[0]["id"] != float64(1) {
		t.Errorf("first hint = %v, want expired", got[0])
	}
	if _, ok := got[1]["expired"]; ok {
		t.Errorf("second hint = %v, want no expired flag", got[1])
	}
}

func TestHandleReactivateHint_Broadcasts(t *testing.T) {
	a := newTestAPI(&mockStore{})
	ch, unsub := a.hub.Subscribe(globalTopic)
	defer unsub()
	if rec := hintRequest(a.Handler(), http.MethodPost, "/api/hints/4/reactivate", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("reactivate: %d %s", rec.Code, rec.Body.String())
	}
	got := recvEvents(t, ch, 50*time.Millisecond)
	if _, ok := got[eventGraphChanged]; !ok || len(got) != 1 {
		t.Fatalf("events = %v, want one %s", got, eventGraphChanged)
	}

	a = newTestAPI(&mockStore{reactivateHintErr: tools.ErrHintActive})
	ch2, unsub2 := a.hub.Subscribe(globalTopic)
	defer unsub2()
	hintRequest(a.Handler(), http.MethodPost, "/api/hints/4/reactivate", `{}`)
	if got := recvEvents(t, ch2, 50*time.Millisecond); len(got) != 0 {
		t.Fatalf("refused reactivation broadcast %v", got)
	}
}

func TestHandleListHints_Empty(t *testing.T) {
	h := newTestAPI(&mockStore{}).Handler()
	rec := hintRequest(h, http.MethodGet, "/api/hints", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("got %d %s, want 200 []", rec.Code, rec.Body.String())
	}
}

func TestHandleReactivateHint_Errors(t *testing.T) {
	cases := []struct {
		err  error
		body string
		want int
	}{
		{nil, ``, http.StatusOK},
		{nil, `{"reason":"still relevant"}`, http.StatusOK},
		{nil, `{"reason":"` + strings.Repeat("é", tools.MaxHintNote+1) + `"}`, http.StatusBadRequest},
		{nil, `not json`, http.StatusBadRequest},
		{tools.ErrNodeNotFound, ``, http.StatusNotFound},
		{tools.ErrNotHint, ``, http.StatusNotFound},
		{tools.ErrHintActive, ``, http.StatusConflict},
		{errors.New("db down"), ``, http.StatusInternalServerError},
	}
	for _, c := range cases {
		h := newTestAPI(&mockStore{reactivateHintErr: c.err}).Handler()
		rec := hintRequest(h, http.MethodPost, "/api/hints/4/reactivate", c.body)
		if rec.Code != c.want {
			t.Errorf("err %v body %.30s: got %d %s, want %d", c.err, c.body, rec.Code, rec.Body.String(), c.want)
		}
	}
}

func TestHandleReactivateHint_Store(t *testing.T) {
	dsn := os.Getenv("ARTEX_TEST_PG")
	if dsn == "" {
		t.Skip("ARTEX_TEST_PG not set")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	taskID, expID, err := s.CreateEngagement(ctx, "api-hint-reactivate goal", "api-hint-reactivate description")
	if err != nil {
		t.Fatal(err)
	}
	id, err := tools.AddHint(ctx, s, expID, "check backups", "", "web-ui", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := New(s, nil, taskID, expID).Handler()

	if rec := hintRequest(h, http.MethodPost, fmt.Sprintf("/api/hints/%d/reactivate", id), `{}`); rec.Code != http.StatusConflict {
		t.Fatalf("reactivate active hint: got %d %s, want 409", rec.Code, rec.Body.String())
	}
	if err := s.ConsumeHint(ctx, expID, id, "qa-alice", "queued intent"); err != nil {
		t.Fatal(err)
	}

	rec := hintRequest(h, http.MethodGet, "/api/hints", "")
	var listed []tools.Node
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed) != 1 {
		t.Fatalf("GET /api/hints: %d %s", rec.Code, rec.Body.String())
	}
	if listed[0].State != tools.StateHintConsumed || listed[0].Payload["consumed_by"] != "qa-alice" {
		t.Fatalf("listed hint = %+v, want consumed by qa-alice", listed[0])
	}

	rec = hintRequest(h, http.MethodPost, fmt.Sprintf("/api/hints/%d/reactivate", id), `{"reason":"backups never checked"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("reactivate: got %d %s", rec.Code, rec.Body.String())
	}
	ov, err := s.GraphOverview(ctx, expID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Hints) != 1 || ov.Hints[0]["reactivate_reason"] != "backups never checked" {
		t.Fatalf("overview hints = %v", ov.Hints)
	}
}
