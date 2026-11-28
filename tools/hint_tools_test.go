package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAckHintRequireIdentity(t *testing.T) {
	setRequireIdentity(t, true)
	ms := &hintMockStore{}
	tool := hintTool(t, ms, "ack_hint")
	sess := WithSessionID(context.Background(), "sess-1")
	r, err := tool.Run(sess, json.RawMessage(`{"node_id": 7}`))
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsError || !strings.Contains(r.Content, "verified identity") || len(ms.consumed) != 0 {
		t.Fatalf("ack without identity: %s, consumed %v; want refused", r.Content, ms.consumed)
	}
	if !strings.Contains(tool.Description, "X-Artex-Identity") {
		t.Errorf("description does not mention the identity requirement: %s", tool.Description)
	}
	r, _ = tool.Run(WithIdentity(sess, "alice"), json.RawMessage(`{"node_id": 7}`))
	if r.IsError || len(ms.consumed) != 1 || ms.consumed[0] != "3/7/alice/" {
		t.Fatalf("ack with identity: %s, consumed %v", r.Content, ms.consumed)
	}
}

func TestAddHintTextLimit(t *testing.T) {
	t.Parallel()
	ms := &hintMockStore{}
	tool := hintTool(t, ms, "add_hint")
	r, _ := tool.Run(context.Background(), json.RawMessage(`{"text":"`+strings.Repeat("a", maxTextLen+1)+`"}`))
	if !r.IsError || !strings.Contains(r.Content, "maximum length") {
		t.Errorf("oversized text: %.80s, want a length error", r.Content)
	}
	if _, err := AddHint(context.Background(), ms, 3, "   ", "", "web-ui", nil); !errors.Is(err, ErrInvalidHint) {
		t.Errorf("blank text: %v, want ErrInvalidHint", err)
	}
	if len(ms.payloads) != 0 {
		t.Errorf("invalid hints stored: %v", ms.payloads)
	}
}

type hintMockStore struct {
	mockStore
	payloads   []map[string]any
	consumed   []string
	consumeErr error
}

func (m *hintMockStore) AddNode(_ context.Context, _ int64, _ string, payload map[string]any, _ int, _, _ string, _ []int64) (int64, error) {
	m.payloads = append(m.payloads, payload)
	return int64(len(m.payloads)), nil
}

func (m *hintMockStore) ConsumeHint(_ context.Context, explorationID, nodeID int64, by, note string) error {
	m.consumed = append(m.consumed, fmt.Sprintf("%d/%d/%s/%s", explorationID, nodeID, by, note))
	return m.consumeErr
}

func hintTool(t *testing.T, ms Store, name string) Tool {
	t.Helper()
	reg := NewRegistry()
	RegisterExplorationTools(reg, ms, 3)
	tool, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("%s not registered", name)
	}
	return tool
}

func TestAddHintExpiresAt(t *testing.T) {
	t.Parallel()
	ms := &hintMockStore{}
	tool := hintTool(t, ms, "add_hint")
	future := time.Now().Add(time.Hour).In(time.FixedZone("x", 3600)).Format(time.RFC3339)
	r, err := tool.Run(context.Background(), json.RawMessage(`{"text":"look at /backup","expires_at":"`+future+`"}`))
	if err != nil || r.IsError {
		t.Fatalf("add_hint: %v %s", err, r.Content)
	}
	want, _ := time.Parse(time.RFC3339, future)
	if got := ms.payloads[0]["expires_at"]; got != want.UTC().Format(time.RFC3339) {
		t.Errorf("expires_at = %v, want %s in UTC", got, future)
	}

	for _, bad := range []string{"tomorrow", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)} {
		r, _ := tool.Run(context.Background(), json.RawMessage(`{"text":"x","expires_at":"`+bad+`"}`))
		if !r.IsError || !strings.Contains(r.Content, "expires_at") {
			t.Errorf("expires_at %q: got %s, want an expires_at error", bad, r.Content)
		}
	}
	if len(ms.payloads) != 1 {
		t.Errorf("bad expiries stored hints: %v", ms.payloads)
	}
}

func TestAckHintRecordsCaller(t *testing.T) {
	t.Parallel()
	ms := &hintMockStore{}
	tool := hintTool(t, ms, "ack_hint")
	ctx := WithIdentity(context.Background(), "qa-alice")
	r, err := tool.Run(ctx, json.RawMessage(`{"node_id": 7, "note": "  queued intent 9 "}`))
	if err != nil || r.IsError {
		t.Fatalf("ack_hint: %v %s", err, r.Content)
	}
	if len(ms.consumed) != 1 || ms.consumed[0] != "3/7/qa-alice/queued intent 9" {
		t.Errorf("ConsumeHint calls = %v", ms.consumed)
	}
	if !strings.Contains(r.Content, "hint 7 consumed by qa-alice") {
		t.Errorf("result = %s", r.Content)
	}

	if _, err := tool.Run(context.Background(), json.RawMessage(`{"node_id": 8}`)); err != nil {
		t.Fatal(err)
	}
	if ms.consumed[1] != "3/8/agent/" {
		t.Errorf("ack without identity or session = %s, want agent", ms.consumed[1])
	}
}

func TestAckHintErrors(t *testing.T) {
	t.Parallel()
	ms := &hintMockStore{consumeErr: fmt.Errorf("hint 7 was consumed by bob at now: %w", ErrHintConsumed)}
	tool := hintTool(t, ms, "ack_hint")
	cases := map[string]string{
		`{}`: "node_id is required",
		`{"node_id": 7, "note": "` + strings.Repeat("é", MaxHintNote+1) + `"}`: "longer than",
		`{"node_id": 7}`: "consumed by bob",
	}
	for in, want := range cases {
		r, err := tool.Run(context.Background(), json.RawMessage(in))
		if err != nil {
			t.Fatal(err)
		}
		if !r.IsError || !strings.Contains(r.Content, want) {
			t.Errorf("%.40s: got %s, want error containing %q", in, r.Content, want)
		}
	}
}
