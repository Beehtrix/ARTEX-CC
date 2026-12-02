package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/store"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func TestScopeRoutesApprovePendingEntry(t *testing.T) {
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
	taskID, expID, err := s.CreateEngagement(ctx, "api-scope goal", "api-scope description")
	if err != nil {
		t.Fatal(err)
	}
	h := New(s, nil, taskID, expID).Handler()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := do(http.MethodPost, "/api/scope", `{"kind":"root_domain","value":"api-scope.example","reason":"rules of engagement"}`); rec.Code != http.StatusOK {
		t.Fatalf("add: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/scope", `{"kind":"cidr","value":"not-a-cidr"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid add: %d, want 400", rec.Code)
	}
	if pending, err := s.AddTaskScope(ctx, taskID, "root_domain", "api-scope-extra.example", "agent proposal", "agent"); err != nil || !pending {
		t.Fatalf("agent widening: pending=%v err=%v, want pending", pending, err)
	}

	rec := do(http.MethodGet, "/api/scope", "")
	var got struct {
		Entries []tools.ScopeEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var proposal tools.ScopeEntry
	for _, e := range got.Entries {
		switch e.Value {
		case "api-scope.example":
			if e.Pending || e.Source != "manual" {
				t.Errorf("operator entry = %+v, want enforced manual", e)
			}
		case "api-scope-extra.example":
			proposal = e
		}
	}
	if !proposal.Pending {
		t.Fatalf("entries = %+v, want the agent entry pending", got.Entries)
	}

	if rec := do(http.MethodPost, "/api/scope/bogus/1/approve", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad table: %d, want 400", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/scope/task/999999999/approve", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown id: %d, want 404", rec.Code)
	}
	if ok, _, _, _ := s.IsInScope(ctx, taskID, "www.api-scope-extra.example"); ok {
		t.Fatal("pending entry is enforced before approval")
	}
	path := "/api/scope/task/" + strconv.FormatInt(proposal.ID, 10)
	if rec := do(http.MethodPost, path+"/approve", ""); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	if ok, _, _, _ := s.IsInScope(ctx, taskID, "www.api-scope-extra.example"); !ok {
		t.Error("approved entry is not enforced")
	}
	if rec := do(http.MethodDelete, path, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if ok, _, _, _ := s.IsInScope(ctx, taskID, "www.api-scope-extra.example"); ok {
		t.Error("deleted entry is still enforced")
	}
}

func TestScopeRoutesMarkBroadEntryIgnored(t *testing.T) {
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
	taskID, expID, err := s.CreateEngagement(ctx, "api-scope-broad goal", "api-scope-broad description")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExecContext(ctx, `INSERT INTO task_scope (task_id, kind, net, source) VALUES ($1, 'cidr', '0.0.0.0/0', 'manual')`, taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskScope(ctx, taskID, "root_domain", "api-scope-broad.example", "", "manual"); err != nil {
		t.Fatal(err)
	}
	h := New(s, nil, taskID, expID).Handler()
	list := func() map[string]tools.ScopeEntry {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scope", nil))
		var got struct {
			Entries []tools.ScopeEntry `json:"entries"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		out := map[string]tools.ScopeEntry{}
		for _, e := range got.Entries {
			out[e.Value] = e
		}
		return out
	}

	entries := list()
	broad, ok := entries["0.0.0.0/0"]
	if !ok || !strings.Contains(broad.Ignored, "too broad") {
		t.Fatalf("broad entry = %+v, want ignored as too broad", broad)
	}
	if e := entries["api-scope-broad.example"]; e.Ignored != "" {
		t.Errorf("narrow entry ignored: %q", e.Ignored)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/scope/task/"+strconv.FormatInt(broad.ID, 10), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := list()["0.0.0.0/0"]; ok {
		t.Error("ignored entry still listed after removal")
	}
}
