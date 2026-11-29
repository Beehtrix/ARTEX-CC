package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func decodeWrapup(t *testing.T, rec *httptest.ResponseRecorder) wrapupResponse {
	t.Helper()
	var out struct {
		tools.Wrapup
		Automatic bool     `json:"automatic"`
		Checklist []string `json:"checklist"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return wrapupResponse{Wrapup: &out.Wrapup, Automatic: out.Automatic, Checklist: out.Checklist}
}

func TestWrapupAPIRoundTrip(t *testing.T) {
	st := &mockStore{}
	invalidated := 0
	a := New(st, nil, 1, 10, WithWrapupChanged(func() { invalidated++ }))
	h := a.Handler()
	ch, unsub := a.hub.Subscribe(globalTopic)
	defer unsub()

	rec := hintRequest(h, http.MethodGet, "/api/wrapup", "")
	if got := decodeWrapup(t, rec); rec.Code != http.StatusOK || got.Level != tools.WrapupNone || !got.Automatic || got.Checklist != nil {
		t.Fatalf("GET before = %d %s", rec.Code, rec.Body.String())
	}

	rec = hintRequest(h, http.MethodPost, "/api/wrapup", `{"level":"hard","reason":"report due"}`)
	if got := decodeWrapup(t, rec); rec.Code != http.StatusOK || got.Level != tools.WrapupHard || len(got.Checklist) != len(tools.WrapupChecklist) {
		t.Fatalf("POST hard = %d %s", rec.Code, rec.Body.String())
	}
	if sig := st.signals[0]; sig.Window != tools.WindowManual || sig.Source != tools.OriginWebUI || sig.ByAgent || sig.Reason != "report due" {
		t.Errorf("signal = %+v", sig)
	}
	if invalidated != 1 {
		t.Errorf("the MCP cache was invalidated %d times, want 1", invalidated)
	}
	if got := recvEvents(t, ch, 50*time.Millisecond); len(got) != 1 {
		t.Errorf("events = %v, want one %s", got, eventWrapupChanged)
	} else if _, ok := got[eventWrapupChanged]; !ok {
		t.Errorf("events = %v, want %s", got, eventWrapupChanged)
	}

	five := time.Now().Add(time.Hour)
	if _, err := st.SetWrapup(context.Background(), 10, tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "near", Source: "runner", Window: tools.WindowFiveHour, ResetsAt: &five}); err != nil {
		t.Fatal(err)
	}
	rec = hintRequest(h, http.MethodGet, "/api/wrapup", "")
	if got := decodeWrapup(t, rec); got.Level != tools.WrapupHard || got.Reason != "report due" || len(got.Windows) != 2 {
		t.Errorf("GET while set = %s", rec.Body.String())
	}

	rec = hintRequest(h, http.MethodPost, "/api/wrapup", `{"level":"none"}`)
	if got := decodeWrapup(t, rec); rec.Code != http.StatusOK || got.Level != tools.WrapupNone || got.Last == nil || got.Last.Level != tools.WrapupHard {
		t.Fatalf("POST none = %d %s", rec.Code, rec.Body.String())
	}
}

func TestWrapupAPIRejectsBadRequests(t *testing.T) {
	a := newTestAPI(&mockStore{})
	h := a.Handler()
	ch, unsub := a.hub.Subscribe(globalTopic)
	defer unsub()
	for name, body := range map[string]string{
		"not json":      `level=soft`,
		"unknown level": `{"level":"urgent","reason":"x"}`,
		"no reason":     `{"level":"soft"}`,
		"long reason":   `{"level":"soft","reason":"` + strings.Repeat("x", tools.MaxWrapupReason+1) + `"}`,
		"oversize body": `{"level":"soft","reason":"x","pad":"` + strings.Repeat("x", maxWrapupBody) + `"}`,
	} {
		if rec := hintRequest(h, http.MethodPost, "/api/wrapup", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if got := recvEvents(t, ch, 50*time.Millisecond); len(got) != 0 {
		t.Errorf("refused requests broadcast %v", got)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/wrapup", strings.NewReader(`{"level":"soft","reason":"x"}`))
	req.Header.Set("Origin", "https://attacker.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin POST = %d, want 403", rec.Code)
	}

	h = newTestAPI(&mockStore{wrapupErr: errors.New("db down")}).Handler()
	if rec := hintRequest(h, http.MethodGet, "/api/wrapup", ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("GET with a store error = %d", rec.Code)
	}
	if rec := hintRequest(h, http.MethodPost, "/api/wrapup", `{"level":"soft","reason":"x"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("POST with a store error = %d", rec.Code)
	}
}

func TestWrapupAPINeedsLogin(t *testing.T) {
	a := New(&mockStore{}, nil, 1, 1, WithDataDir(t.TempDir()), WithAuthRequired(true))
	h := a.Handler()
	if w := authDo(h, "GET", "/api/wrapup", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("GET without a session = %d, want 401", w.Code)
	}
	if w := authDo(h, "POST", "/api/wrapup", `{"level":"soft","reason":"x"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("POST without a session = %d, want 401", w.Code)
	}
}

func TestWrapupToolsBroadcastWrapupChanged(t *testing.T) {
	for _, name := range []string{"request_wrapup", "clear_wrapup", "wrapup_signal"} {
		if got := changeEvent(name); got != eventWrapupChanged {
			t.Errorf("changeEvent(%s) = %s", name, got)
		}
	}
}
