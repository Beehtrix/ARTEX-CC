package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

type hookHarness struct {
	a     *API
	r     *Runner
	clock *fakeClock
}

func newHookHarness(t *testing.T, opts ...Option) *hookHarness {
	t.Helper()
	dataDir := t.TempDir()
	r := NewRunner(writeFakeClaude(t, "cat >/dev/null\n"), "/tmp/mcp.json", dataDir, 2)
	clock := &fakeClock{t: time.Now()}
	r.now = clock.Now
	if err := r.SetHooks("http://127.0.0.1:1/runner/pretooluse"); err != nil {
		t.Fatal(err)
	}
	a := New(&mockStore{}, nil, 1, 1, append([]Option{WithDataDir(dataDir), WithRunner(r)}, opts...)...)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		r.StopAll(ctx)
	})
	return &hookHarness{a: a, r: r, clock: clock}
}

// startBusy starts a conversation and sends it a message, so it is in a turn.
func (h *hookHarness) startBusy(t *testing.T) string {
	t.Helper()
	conv, err := h.a.chat.Create(CreateConversationRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.r.Send(conv.ID, "go"); err != nil {
		t.Fatal(err)
	}
	return conv.ID
}

func (h *hookHarness) call(t *testing.T, id, tool string) hookDecision {
	t.Helper()
	body := `{"conversation":"` + id + `","tool_name":"` + tool + `","tool_input":{}}`
	req := httptest.NewRequest(http.MethodPost, "/runner/pretooluse", strings.NewReader(body))
	req.Header.Set(scopeTokenHdr, h.r.ScopeToken())
	rec := httptest.NewRecorder()
	h.a.RunnerHookHandler().ServeHTTP(rec, req)
	var d hookDecision
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
	return d
}

func (h *hookHarness) rc(id string) *runningConv {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	return h.r.processes[id]
}

func TestApprovalWaitHoldsOffTheGraceStop(t *testing.T) {
	h := newHookHarness(t, WithApprovalTimeout(time.Hour))
	rules := []InterceptRule{{ID: "r1", Pattern: "Write", Scope: "tool_name", Action: "ask", Enabled: true}}
	if err := h.a.files.WriteJSON(interceptRulesPath, rules); err != nil {
		t.Fatal(err)
	}
	id := h.startBusy(t)
	h.r.wrapupRateLimit("", fiveHour(0.96, h.clock.Now().Add(2*time.Hour)))

	done := make(chan hookDecision, 1)
	go func() { done <- h.call(t, id, "Write") }()
	var apID string
	waitFor(t, func() bool {
		list, _ := h.a.loadApprovals()
		for _, ap := range list {
			if ap.Status == "pending" && h.a.approvals.waiting(ap.ID) {
				apID = ap.ID
				return true
			}
		}
		return false
	})

	h.clock.Advance(10 * time.Minute)
	if !h.r.inTurn(id) {
		t.Fatal("conversation not in a turn")
	}
	if _, quiet := h.r.quietSince(id, time.Time{}); quiet {
		t.Error("a call waiting for approval counts as quiet")
	}
	h.r.checkWrapup(context.Background())
	h.r.wrapup.mu.Lock()
	stopping := h.r.wrapup.stopping[id]
	h.r.wrapup.mu.Unlock()
	if stopping {
		t.Error("the grace stop took a conversation waiting for an approval")
	}

	h.r.stopProcess(id)
	d := <-done
	if d.Decision != "deny" || !strings.Contains(d.Reason, "was stopped") {
		t.Errorf("decision after the stop = %+v", d)
	}
	list, _ := h.a.loadApprovals()
	if len(list) != 1 || list[0].ID != apID || list[0].Status != "expired" || list[0].DecidedBy != "stopped" {
		t.Errorf("approvals after the stop = %+v", list)
	}
	if _, quiet := h.r.quietSince(id, time.Time{}); !quiet {
		t.Error("still busy after the approval wait ended")
	}
}

func TestUsageGateCoversStateChangingArtexTools(t *testing.T) {
	h := newHookHarness(t, WithToolList([]tools.Tool{{Name: "start_intent"}, {Name: "graph_overview", ReadOnly: true}}),
		WithGateTools([]tools.Tool{{Name: "list_sessions", ReadOnly: true}, {Name: "switch_engagement"}}))
	id := h.startBusy(t)

	for tool, want := range map[string]string{
		"mcp__artex__start_intent":      gateBeforeUsage,
		"mcp__artex__list_sessions":     "",
		"mcp__artex__switch_engagement": gateBeforeUsage,
		"mcp__artex__unknown_tool":      gateBeforeUsage,
		"mcp__artex__graph_overview":    "",
		"mcp__other__start_intent":      "",
		"Write":                         "",
	} {
		d := h.call(t, id, tool)
		if got := map[bool]string{true: d.Reason}[d.Decision == "deny"]; got != want {
			t.Errorf("%s before the first reading = %+v, want reason %q", tool, d, want)
		}
	}

	rc := h.rc(id)
	rc.toolResulted.Store(true)
	rc.readUsage.Store(true)
	if d := h.call(t, id, "mcp__artex__start_intent"); d.Decision != "allow" {
		t.Errorf("after the reading = %+v", d)
	}

	h.r.wrapup.mu.Lock()
	h.r.wrapup.holding[id] = true
	h.r.wrapup.mu.Unlock()
	if d := h.call(t, id, "mcp__artex__start_intent"); d.Reason != gateHeld {
		t.Errorf("while holding = %+v", d)
	}
	if d := h.call(t, id, "mcp__artex__graph_overview"); d.Decision != "allow" {
		t.Errorf("read-only tool while holding = %+v", d)
	}
}
