package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type wrapupMockStore struct {
	*intentMockStore
	wrapup  Wrapup
	signals []WrapupSignal
}

func newWrapupMockStore() *wrapupMockStore {
	return &wrapupMockStore{intentMockStore: newIntentMockStore(), wrapup: Wrapup{Level: WrapupNone}}
}

func (m *wrapupMockStore) GetWrapup(context.Context, int64) (*Wrapup, error) {
	w := m.wrapup
	return &w, nil
}

func (m *wrapupMockStore) SetWrapup(_ context.Context, _ int64, sig WrapupSignal) (*Wrapup, error) {
	m.signals = append(m.signals, sig)
	switch {
	case m.wrapup.Active() && m.wrapup.Manual() && sig.Window != WindowManual:
	case sig.Level == WrapupNone && m.wrapup.Active():
		m.wrapup.LastLevel, m.wrapup.Level, m.wrapup.ClearedBy = m.wrapup.Level, WrapupNone, sig.Source
	case sig.Level != WrapupNone:
		m.wrapup = Wrapup{Level: sig.Level, Reason: sig.Reason, Source: sig.Source, Window: sig.Window, Utilization: sig.Utilization, ResetsAt: sig.ResetsAt}
	}
	return m.GetWrapup(context.Background(), 0)
}

func wrapupRegistry(m Store) *Registry {
	reg := NewRegistry()
	RegisterAll(reg, m, 1, 1)
	return reg
}

func run(t *testing.T, reg *Registry, ctx context.Context, name, in string) Result {
	t.Helper()
	tool, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("no tool %q", name)
	}
	r, err := tool.Run(ctx, json.RawMessage(in))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

func TestParseWrapupSetting(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{"": true, "on": true, " ON ": true, "true": true, "1": true, "off": false, "Off": false, "false": false, "0": false} {
		got, err := ParseWrapupSetting(in)
		if err != nil || got != want {
			t.Errorf("ParseWrapupSetting(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseWrapupSetting("sometimes"); err == nil {
		t.Error("ParseWrapupSetting accepted an unknown value")
	}
}

func TestWrapupSignalValidate(t *testing.T) {
	t.Parallel()
	neg := -0.1
	cases := map[string]WrapupSignal{
		"unknown level":    {Level: "medium", Reason: "r", Window: WindowManual},
		"unknown window":   {Level: WrapupSoft, Reason: "r", Window: "hourly"},
		"missing window":   {Level: WrapupSoft, Reason: "r"},
		"missing reason":   {Level: WrapupSoft, Reason: "  ", Window: WindowManual},
		"long reason":      {Level: WrapupSoft, Reason: strings.Repeat("x", MaxWrapupReason+1), Window: WindowManual},
		"long source":      {Level: WrapupSoft, Reason: "r", Source: strings.Repeat("s", MaxWrapupSource+1), Window: WindowManual},
		"negative utility": {Level: WrapupSoft, Reason: "r", Window: WindowFiveHour, Utilization: &neg},
	}
	for name, sig := range cases {
		if err := sig.Validate(); !errors.Is(err, ErrInvalidWrapup) {
			t.Errorf("%s: Validate = %v, want ErrInvalidWrapup", name, err)
		}
	}
	ok := WrapupSignal{Level: WrapupNone, Window: WindowBudget}
	if err := ok.Validate(); err != nil {
		t.Errorf("a clear needs no reason: %v", err)
	}
}

func TestWrapupNoticeIsShortAndComplete(t *testing.T) {
	t.Parallel()
	for _, level := range []string{WrapupSoft, WrapupHard} {
		n := WrapupNotice(level)
		if utf8.RuneCountInString(n) >= 300 {
			t.Errorf("%s notice is %d characters, want under 300", level, utf8.RuneCountInString(n))
		}
		for _, want := range []string{"stop starting work", "facts, findings and coverage", "restore target changes", "complete_intent", "cancel_intent", "release_intent", "resume note", "log_activity", "wrapup", "stop."} {
			if !strings.Contains(n, want) {
				t.Errorf("%s notice lacks %q: %s", level, want, n)
			}
		}
	}
	if !strings.Contains(WrapupNotice(WrapupHard), "hard") || strings.Contains(WrapupNotice(WrapupSoft), "hard") {
		t.Error("the notice does not name its level")
	}
}

// Not parallel: these tests flip WrapupAutomatic.
func TestEffectiveWrapup(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	auto := &Wrapup{Level: WrapupSoft, Reason: "near", Window: WindowFiveHour, ResetsAt: &future}
	manual := &Wrapup{Level: WrapupHard, Reason: "stop", Window: WindowManual, ResetsAt: &past}

	if got := EffectiveWrapup(auto, now); got.Level != WrapupSoft {
		t.Errorf("live automatic state = %+v", got)
	}
	expired := *auto
	expired.ResetsAt = &past
	if got := EffectiveWrapup(&expired, now); got.Level != WrapupNone || got.LastLevel != WrapupSoft || got.ClearedAt == nil {
		t.Errorf("automatic state past resets_at = %+v, want none with last_level", got)
	}
	if got := EffectiveWrapup(manual, now); got.Level != WrapupHard {
		t.Errorf("manual state ignores resets_at, got %+v", got)
	}
	if got := EffectiveWrapup(nil, now); got.Level != WrapupNone {
		t.Errorf("nil state = %+v", got)
	}

	WrapupAutomatic = false
	t.Cleanup(func() { WrapupAutomatic = true })
	if got := EffectiveWrapup(auto, now); got.Level != WrapupNone || got.LastLevel != "" {
		t.Errorf("automatic state with ARTEX_WRAPUP=off = %+v, want none", got)
	}
	if got := EffectiveWrapup(manual, now); got.Level != WrapupHard {
		t.Errorf("manual state with ARTEX_WRAPUP=off = %+v, want it kept", got)
	}
}

func TestSignalWrapupOptOut(t *testing.T) {
	m := newWrapupMockStore()
	WrapupAutomatic = false
	t.Cleanup(func() { WrapupAutomatic = true })
	ctx := context.Background()

	_, err := SignalWrapup(ctx, m, 1, WrapupSignal{Level: WrapupSoft, Reason: "near", Source: "runner", Window: WindowFiveHour})
	if !errors.Is(err, ErrWrapupDisabled) || len(m.signals) != 0 {
		t.Fatalf("automatic signal with ARTEX_WRAPUP=off: %v, %d stored", err, len(m.signals))
	}
	w, err := SignalWrapup(ctx, m, 1, WrapupSignal{Level: WrapupSoft, Reason: "operator", Source: "web-ui", Window: WindowManual})
	if err != nil || w.Level != WrapupSoft {
		t.Fatalf("manual signal with ARTEX_WRAPUP=off = %+v, %v", w, err)
	}
}

func TestWrapupViews(t *testing.T) {
	t.Parallel()
	now := time.Now()
	set := now.Add(-time.Hour)
	active, last := WrapupViews(&Wrapup{Level: WrapupSoft, Reason: "near", Window: WindowSevenDay, SetAt: &set}, now)
	if active == nil || last != nil || active.Level != WrapupSoft || len(active.Checklist) != len(WrapupChecklist) {
		t.Errorf("active views = %+v, %+v", active, last)
	}
	cleared := now.Add(-time.Minute)
	active, last = WrapupViews(&Wrapup{Level: WrapupNone, LastLevel: WrapupHard, Reason: "near", Window: WindowSevenDay, ClearedAt: &cleared, ClearedBy: "web-ui"}, now)
	if active != nil || last == nil || last.Level != WrapupHard || last.ClearedBy != "web-ui" {
		t.Errorf("recently cleared views = %+v, %+v", active, last)
	}
	old := now.Add(-RecentWrapup - time.Minute)
	if active, last = WrapupViews(&Wrapup{Level: WrapupNone, LastLevel: WrapupHard, ClearedAt: &old}, now); active != nil || last != nil {
		t.Errorf("long-cleared views = %+v, %+v", active, last)
	}
	if active, last = WrapupViews(&Wrapup{Level: WrapupNone}, now); active != nil || last != nil {
		t.Errorf("never set views = %+v, %+v", active, last)
	}
}

func TestRequestAndClearWrapupRoundTrip(t *testing.T) {
	t.Parallel()
	m := newWrapupMockStore()
	reg := wrapupRegistry(m)
	ctx := WithSessionID(context.Background(), "sess-a")

	r := run(t, reg, ctx, "request_wrapup", `{"reason": "operator wants a report"}`)
	if r.IsError {
		t.Fatalf("request_wrapup: %s", r.Content)
	}
	sig := m.signals[0]
	if sig.Level != WrapupSoft || sig.Window != WindowManual || sig.Source != "agent "+OwnerLabel("sess-a") {
		t.Errorf("request_wrapup signal = %+v", sig)
	}
	var ov Overview
	if r := run(t, reg, ctx, "graph_overview", `{}`); json.Unmarshal([]byte(r.Content), &ov) != nil || ov.Wrapup == nil || ov.Wrapup.Reason != "operator wants a report" {
		t.Fatalf("graph_overview while wrapping up = %s", r.Content)
	}

	if r := run(t, reg, ctx, "request_wrapup", `{"reason": "x", "level": "none"}`); !r.IsError {
		t.Errorf("request_wrapup accepted level none: %s", r.Content)
	}
	if r := run(t, reg, ctx, "request_wrapup", `{"reason": "x", "level": "urgent"}`); !r.IsError {
		t.Errorf("request_wrapup accepted an unknown level: %s", r.Content)
	}
	if r := run(t, reg, ctx, "request_wrapup", `{"reason": "   "}`); !r.IsError {
		t.Errorf("request_wrapup accepted an empty reason: %s", r.Content)
	}

	r = run(t, reg, ctx, "clear_wrapup", `{}`)
	var w Wrapup
	if r.IsError || json.Unmarshal([]byte(r.Content), &w) != nil || w.Level != WrapupNone || w.LastLevel != WrapupSoft {
		t.Fatalf("clear_wrapup = %s", r.Content)
	}
	ov = Overview{}
	if r := run(t, reg, ctx, "graph_overview", `{}`); json.Unmarshal([]byte(r.Content), &ov) != nil || ov.Wrapup != nil || ov.LastWrapup == nil || ov.LastWrapup.Level != WrapupSoft {
		t.Fatalf("graph_overview after clear = %s", r.Content)
	}
}

func TestHardWrapupRefusesNewWorkOnly(t *testing.T) {
	t.Parallel()
	m := newWrapupMockStore()
	for id := int64(10); id <= 13; id++ {
		m.nodes[id] = &Node{ID: id, Kind: KindIntent, State: "open"}
	}
	reg := wrapupRegistry(m)
	ctx := WithSessionID(context.Background(), "sess-a")
	for _, id := range []string{"10", "11", "12"} {
		if r := run(t, reg, ctx, "start_intent", `{"node_id": `+id+`}`); r.IsError {
			t.Fatalf("start_intent %s before wrap-up: %s", id, r.Content)
		}
	}

	m.wrapup = Wrapup{Level: WrapupSoft, Reason: "near", Window: WindowFiveHour}
	if r := run(t, reg, ctx, "add_intent", `{"summary": "test the login form"}`); r.IsError {
		t.Errorf("add_intent at soft: %s", r.Content)
	}

	m.wrapup.Level = WrapupHard
	for name, in := range map[string]string{
		"start_intent": `{"node_id": 13}`,
		"add_intent":   `{"summary": "test the search form"}`,
	} {
		if r := run(t, reg, ctx, name, in); !r.IsError || r.Content != WrapupRefusal {
			t.Errorf("%s at hard = %q, want the wrap-up refusal", name, r.Content)
		}
	}
	if r := run(t, reg, ctx, "add_intent", `{"intents": [{"summary": "a"}, {"summary": "b"}]}`); r.Content != WrapupRefusal {
		t.Errorf("batch add_intent at hard = %q", r.Content)
	}

	for name, in := range map[string]string{
		"release_intent":        `{"node_id": 10, "note": "login tested, search left"}`,
		"complete_intent":       `{"node_id": 11, "summary": "done"}`,
		"cancel_intent":         `{"node_id": 12, "reason": "out of time"}`,
		"record_fact":           `{"text": "login has no rate limit", "intent_id": 11}`,
		"report_finding":        `{"vulnclass": "sqli", "severity": "high", "summary": "search is injectable"}`,
		"record_coverage":       `{"surface": "/login", "risk_area": "auth", "outcome": "tested"}`,
		"record_target_restore": `{"change_ids": [1], "observed": "sha256:00"}`,
		"log_activity":          `{"action": "wrapup", "summary": "saved state"}`,
		"list_changes":          `{"since": "2026-01-01T00:00:00Z"}`,
		"graph_overview":        `{}`,
	} {
		if r := run(t, reg, ctx, name, in); r.Content == WrapupRefusal {
			t.Errorf("%s was refused at hard", name)
		}
	}
	if m.nodes[10].State != "open" || m.nodes[11].State != "done" || m.nodes[12].State != "stopped" {
		t.Errorf("intent states after wrap-up: %s %s %s", m.nodes[10].State, m.nodes[11].State, m.nodes[12].State)
	}
}
