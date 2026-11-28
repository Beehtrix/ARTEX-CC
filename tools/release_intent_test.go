package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func (m *intentMockStore) ReleaseIntent(_ context.Context, _, id int64, holder, by, note string) error {
	n, ok := m.nodes[id]
	if !ok {
		return fmt.Errorf("node %d: %w", id, ErrNodeNotFound)
	}
	c, held := m.claims[id]
	if n.State != "running" || !held || c.Owner != holder {
		return fmt.Errorf("intent %d: %w", id, ErrNotClaimHolder)
	}
	n.State = "open"
	delete(m.claims, id)
	if n.Payload == nil {
		n.Payload = map[string]any{}
	}
	n.Payload["resume_note"], n.Payload["released_by"], n.Payload["released_at"] = note, by, "2026-11-28T10:00:00Z"
	return nil
}

func releaseRegistry(ms *intentMockStore) (start, release Tool) {
	reg := NewRegistry()
	RegisterIntentTools(reg, ms, 1)
	start, _ = reg.Lookup("start_intent")
	release, _ = reg.Lookup("release_intent")
	return start, release
}

func TestReleaseIntentHandsTheNoteToTheNextClaimant(t *testing.T) {
	t.Parallel()
	ms := newIntentMockStore()
	ms.nodes[10] = &Node{ID: 10, Kind: KindIntent, State: "open"}
	start, release := releaseRegistry(ms)
	ctxA := WithSessionID(context.Background(), "sess-a")
	ctxB := WithSessionID(context.Background(), "sess-b")

	if r, _ := start.Run(ctxA, json.RawMessage(`{"node_id": 10}`)); r.IsError {
		t.Fatalf("start: %s", r.Content)
	}
	r, _ := release.Run(ctxA, json.RawMessage(`{"node_id": 10, "note": "  jpg bypass works, try php next  "}`))
	if r.IsError || r.Content != "intent 10 released; it is open again and its next claimant sees your note" {
		t.Fatalf("release = %q", r.Content)
	}
	p := ms.nodes[10].Payload
	if ms.nodes[10].State != "open" || p["resume_note"] != "jpg bypass works, try php next" || p["released_by"] != OwnerLabel("sess-a") {
		t.Fatalf("released intent = %s %v", ms.nodes[10].State, p)
	}

	r, _ = start.Run(ctxB, json.RawMessage(`{"node_id": 10}`))
	if r.IsError || strings.Count(r.Content, "\n") != 1 {
		t.Fatalf("next start = %q, want the claim line and one JSON line", r.Content)
	}
	first, extra := splitClaimResult(t, r.Content)
	if !strings.HasPrefix(first, "intent 10 is now running; claimed by "+OwnerLabel("sess-b")+" until ") {
		t.Errorf("first line = %q, want the claim line unchanged", first)
	}
	if extra["resume_note"] != "jpg bypass works, try php next" || extra["released_by"] != OwnerLabel("sess-a") || extra["released_at"] != "2026-11-28T10:00:00Z" {
		t.Errorf("extra = %v, want the resume note with who released it and when", extra)
	}
	if r, _ := start.Run(ctxB, json.RawMessage(`{"node_id": 10}`)); r.IsError || strings.Contains(r.Content, "\n") {
		t.Errorf("renewal = %q, want the claim line alone", r.Content)
	}
}

func TestReleaseIntentRefusals(t *testing.T) {
	t.Parallel()
	ms := newIntentMockStore()
	ms.nodes[10] = &Node{ID: 10, Kind: KindIntent, State: "open"}
	start, release := releaseRegistry(ms)
	ctxA := WithSessionID(context.Background(), "sess-a")
	if r, _ := start.Run(ctxA, json.RawMessage(`{"node_id": 10}`)); r.IsError {
		t.Fatalf("start: %s", r.Content)
	}

	for _, tc := range []struct {
		name string
		ctx  context.Context
		in   string
		want string
	}{
		{"no node", ctxA, `{"note": "n"}`, "node_id is required"},
		{"no note", ctxA, `{"node_id": 10}`, "note is required"},
		{"blank note", ctxA, `{"node_id": 10, "note": "   "}`, "note is required"},
		{"long note", ctxA, fmt.Sprintf(`{"node_id": 10, "note": %q}`, strings.Repeat("é", maxResumeNote+1)), "longer than 2000"},
		{"no session or owner", context.Background(), `{"node_id": 10, "note": "n"}`, "pass owner"},
		{"another session", WithSessionID(context.Background(), "sess-b"), `{"node_id": 10, "note": "n"}`, ErrNotClaimHolder.Error()},
		{"another owner in the session", ctxA, `{"node_id": 10, "note": "n", "owner": "x"}`, ErrNotClaimHolder.Error()},
	} {
		r, _ := release.Run(tc.ctx, json.RawMessage(tc.in))
		if !r.IsError || !strings.Contains(r.Content, tc.want) {
			t.Errorf("%s: result = %q, want an error containing %q", tc.name, r.Content, tc.want)
		}
	}
	if ms.nodes[10].State != "running" || ms.claims[10].Owner != "sess-a" || ms.nodes[10].Payload["resume_note"] != nil {
		t.Errorf("refused releases changed the intent: %s %v %v", ms.nodes[10].State, ms.claims[10], ms.nodes[10].Payload)
	}
	if r, _ := release.Run(ctxA, json.RawMessage(fmt.Sprintf(`{"node_id": 10, "note": %q}`, strings.Repeat("é", maxResumeNote)))); r.IsError {
		t.Errorf("note at the limit refused: %s", r.Content)
	}
}

func TestReleaseIntentParentCannotReleaseASubdividedClaim(t *testing.T) {
	t.Parallel()
	ms := newIntentMockStore()
	ms.nodes[10] = &Node{ID: 10, Kind: KindIntent, State: "open"}
	start, release := releaseRegistry(ms)
	if r, _ := start.Run(testSessionCtx, json.RawMessage(`{"node_id": 10, "owner": "sub"}`)); r.IsError {
		t.Fatalf("start: %s", r.Content)
	}
	r, _ := release.Run(testSessionCtx, json.RawMessage(`{"node_id": 10, "note": "n"}`))
	if !r.IsError || !strings.Contains(r.Content, "pass the same owner") {
		t.Errorf("parent release = %q, want a refusal asking for the owner", r.Content)
	}
	if r, _ := release.Run(testSessionCtx, json.RawMessage(`{"node_id": 10, "note": "n", "owner": "sub"}`)); r.IsError {
		t.Errorf("release with the claiming owner: %s", r.Content)
	}
}

func TestReleaseIntentNamesItsUnrestoredChanges(t *testing.T) {
	t.Parallel()
	ms := newIntentMockStore()
	ms.nodes[10] = &Node{ID: 10, Kind: KindIntent, State: "open"}
	c := unownedChange(7, "intent_open", 0)
	c.IntentID = 10
	ms.changes = append(ms.changes, c, unownedChange(8, "no_intent", time.Minute))
	start, release := releaseRegistry(ms)
	if r, _ := start.Run(testSessionCtx, json.RawMessage(`{"node_id": 10}`)); r.IsError {
		t.Fatalf("start: %s", r.Content)
	}
	r, _ := release.Run(testSessionCtx, json.RawMessage(`{"node_id": 10, "note": "restore #7 from C:\\backup"}`))
	if r.IsError || !strings.Contains(r.Content, "\nIts 1 unrestored target change(s) (#7) have no live owner") || strings.Contains(r.Content, "#8") {
		t.Errorf("release = %q, want a line naming change 7 only", r.Content)
	}
}

func TestCloseIntentClearsReleaseFields(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"complete_intent", "cancel_intent"} {
		ms := newIntentMockStore()
		ms.nodes[10] = &Node{ID: 10, Kind: KindIntent, State: "open", Payload: map[string]any{
			"resume_note": "half done", "released_by": "h-a", "released_at": "2026-11-28T10:00:00Z",
			"history": []any{map[string]any{"released_by": "h-a", "resume_note": "half done"}},
		}}
		reg := NewRegistry()
		RegisterIntentTools(reg, ms, 1)
		closer, _ := reg.Lookup(tool)
		if r, _ := closer.Run(testSessionCtx, json.RawMessage(`{"node_id": 10}`)); r.IsError {
			t.Fatalf("%s: %s", tool, r.Content)
		}
		p := ms.nodes[10].Payload
		for _, k := range []string{"resume_note", "released_by", "released_at"} {
			if _, ok := p[k]; ok {
				t.Errorf("%s left %s in the payload: %v", tool, k, p)
			}
		}
		if h, _ := p["history"].([]any); len(h) != 1 {
			t.Errorf("%s changed the history: %v", tool, p["history"])
		}
	}
}
