package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// mergeWrapup applies PlanWrapup's writes to rows, as the store does.
func mergeWrapup(rows, writes []WrapupRow) []WrapupRow {
	out := slices.Clone(rows)
	for _, w := range writes {
		if i := slices.IndexFunc(out, func(r WrapupRow) bool { return r.Window == w.Window }); i >= 0 {
			out[i] = w
		} else {
			out = append(out, w)
		}
	}
	return out
}

type wrapupMockStore struct {
	*intentMockStore
	rows    []WrapupRow
	now     time.Time
	signals []WrapupSignal
}

func newWrapupMockStore() *wrapupMockStore {
	return &wrapupMockStore{intentMockStore: newIntentMockStore(), now: time.Now()}
}

func (m *wrapupMockStore) GetWrapup(context.Context, int64) (*WrapupRows, error) {
	return &WrapupRows{Rows: slices.Clone(m.rows), Now: m.now}, nil
}

func (m *wrapupMockStore) SetWrapup(_ context.Context, _ int64, sig WrapupSignal) (*WrapupRows, error) {
	m.signals = append(m.signals, sig)
	writes, err := PlanWrapup(m.rows, sig, m.now)
	if err != nil {
		return nil, err
	}
	m.rows = mergeWrapup(m.rows, writes)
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

// planner drives PlanWrapup the way the store does, on a test clock.
type planner struct {
	t    *testing.T
	rows []WrapupRow
	now  time.Time
}

func newPlanner(t *testing.T) *planner {
	return &planner{t: t, now: time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)}
}

func (p *planner) signal(sig WrapupSignal) []WrapupRow {
	p.t.Helper()
	if err := sig.Validate(); err != nil {
		p.t.Fatalf("Validate(%+v): %v", sig, err)
	}
	writes, err := PlanWrapup(p.rows, sig, p.now)
	if err != nil {
		p.t.Fatalf("PlanWrapup(%+v): %v", sig, err)
	}
	p.rows = mergeWrapup(p.rows, writes)
	return writes
}

func (p *planner) effective() *Wrapup {
	return ResolveWrapup(&WrapupRows{Rows: p.rows, Now: p.now})
}

func (p *planner) row(window string) WrapupRow {
	for _, r := range p.rows {
		if r.Window == window {
			return r
		}
	}
	p.t.Fatalf("no %s row", window)
	return WrapupRow{}
}

func auto(level, window, reason string, resets *time.Time) WrapupSignal {
	return WrapupSignal{Level: level, Window: window, Reason: reason, Source: "runner", ResetsAt: resets}
}

func operator(level, reason string) WrapupSignal {
	return WrapupSignal{Level: level, Window: WindowManual, Reason: reason, Source: OriginWebUI}
}

func agent(level, reason, source string) WrapupSignal {
	return WrapupSignal{Level: level, Window: WindowManual, Reason: reason, Source: source, ByAgent: true}
}

func at(t time.Time) *time.Time { return &t }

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
	neg, over := -0.1, 1.2
	cases := map[string]WrapupSignal{
		"unknown level":     {Level: "medium", Reason: "r", Window: WindowManual},
		"unknown window":    {Level: WrapupSoft, Reason: "r", Window: "hourly"},
		"missing window":    {Level: WrapupSoft, Reason: "r"},
		"missing reason":    {Level: WrapupSoft, Reason: "  ", Window: WindowManual},
		"long reason":       {Level: WrapupSoft, Reason: strings.Repeat("x", MaxWrapupReason+1), Window: WindowManual},
		"long source":       {Level: WrapupSoft, Reason: "r", Source: strings.Repeat("s", MaxWrapupSource+1), Window: WindowManual},
		"negative fraction": {Level: WrapupSoft, Reason: "r", Window: WindowFiveHour, Utilization: &neg},
		"percent not frac":  {Level: WrapupSoft, Reason: "r", Window: WindowFiveHour, Utilization: &over},
		"agent automatic":   {Level: WrapupSoft, Reason: "r", Window: WindowFiveHour, ByAgent: true},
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
		if !strings.HasPrefix(n, WrapupNoticeMark) {
			t.Errorf("%s notice does not start with the mark", level)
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

func TestWrapupWindowsDoNotClobberEachOther(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	fiveReset, weekReset := p.now.Add(2*time.Hour), p.now.Add(72*time.Hour)

	p.signal(auto(WrapupHard, WindowFiveHour, "five-hour window near", &fiveReset))
	p.signal(auto(WrapupSoft, WindowSevenDay, "weekly window near", &weekReset))
	if w := p.effective(); w.Level != WrapupHard || w.Window != WindowFiveHour || len(w.Windows) != 2 {
		t.Fatalf("hard five_hour with soft seven_day = %+v", w)
	}
	p.signal(auto(WrapupNone, WindowSevenDay, "", nil))
	if w := p.effective(); w.Level != WrapupHard || len(w.Windows) != 1 {
		t.Errorf("a healthy seven_day lowered five_hour: %+v", w)
	}
	p.signal(auto(WrapupSoft, WindowSevenDay, "weekly window near", &weekReset))
	p.signal(auto(WrapupNone, WindowFiveHour, "", nil))
	if w := p.effective(); w.Level != WrapupSoft || w.Window != WindowSevenDay {
		t.Errorf("after five_hour clears = %+v, want seven_day soft", w)
	}

	p.signal(operator(WrapupSoft, "operator stop"))
	p.signal(auto(WrapupNone, WindowSevenDay, "", nil))
	if w := p.effective(); w.Level != WrapupSoft || w.Window != WindowManual {
		t.Errorf("an automatic clear ended the manual wrap-up: %+v", w)
	}
	p.signal(auto(WrapupHard, WindowFiveHour, "limit", &fiveReset))
	if w := p.effective(); w.Level != WrapupHard || p.row(WindowManual).Level != WrapupSoft {
		t.Errorf("automatic hard over manual soft = %+v, manual row %+v", w, p.row(WindowManual))
	}
}

func TestWrapupEffectivePrefersManualOnATie(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	p.signal(auto(WrapupSoft, WindowFiveHour, "near", at(p.now.Add(time.Hour))))
	p.signal(operator(WrapupSoft, "operator stop"))
	if w := p.effective(); w.Window != WindowManual || w.Reason != "operator stop" {
		t.Errorf("tie = %+v", w)
	}
}

func TestWrapupRepeatDedupesOnLevelAndWindow(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	util := 0.86
	sig := auto(WrapupSoft, WindowFiveHour, "five-hour window at 86%", at(p.now.Add(time.Hour)))
	sig.Utilization = &util
	p.signal(sig)
	first := p.row(WindowFiveHour)

	p.now = p.now.Add(time.Minute)
	util2 := 0.88
	sig.Utilization, sig.Reason = &util2, "five-hour window at 88%"
	p.signal(sig)
	r := p.row(WindowFiveHour)
	if !r.UpdatedAt.Equal(*first.UpdatedAt) || !r.SetAt.Equal(*first.SetAt) {
		t.Errorf("a repeated level bumped updated_at or set_at: %+v", r)
	}
	if *r.Utilization != 0.88 || r.Reason != "five-hour window at 88%" || !r.SignaledAt.Equal(p.now) {
		t.Errorf("a repeated level did not refresh the row: %+v", r)
	}

	sig.Level = WrapupHard
	p.signal(sig)
	if r := p.row(WindowFiveHour); !r.UpdatedAt.Equal(p.now) || !r.SetAt.Equal(*first.SetAt) {
		t.Errorf("escalation = %+v, want updated_at bumped and set_at kept", r)
	}
}

func TestWrapupReactivatesAfterExpiry(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	resets := p.now.Add(time.Hour)
	p.signal(auto(WrapupSoft, WindowFiveHour, "near", &resets))
	first := p.row(WindowFiveHour)

	p.now = resets.Add(time.Minute)
	w := p.effective()
	if w.Level != WrapupNone || w.Last == nil || w.Last.EndedBy != "expired" || !w.Last.EndedAt.Equal(resets) {
		t.Fatalf("after resets_at = %+v", w)
	}
	p.signal(auto(WrapupSoft, WindowFiveHour, "near", at(p.now.Add(5*time.Hour))))
	r := p.row(WindowFiveHour)
	if r.SetAt.Equal(*first.SetAt) || !r.UpdatedAt.Equal(p.now) {
		t.Errorf("re-crossing after expiry = %+v, want a fresh set_at and updated_at", r)
	}
}

func TestWrapupStaleAutomaticStateExpires(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	p.signal(auto(WrapupSoft, WindowSpend, "spend near cap", nil))
	p.now = p.now.Add(WrapupStaleAfter - time.Minute)
	p.signal(auto(WrapupSoft, WindowSpend, "spend near cap", nil))
	p.now = p.now.Add(WrapupStaleAfter - time.Minute)
	if w := p.effective(); w.Level != WrapupSoft {
		t.Errorf("a refreshed signal went stale early: %+v", w)
	}
	p.now = p.now.Add(2 * time.Minute)
	if w := p.effective(); w.Level != WrapupNone || w.Last == nil || w.Last.EndedBy != "expired" {
		t.Errorf("a silent source left the state on: %+v", w)
	}
}

func TestWrapupTimedOperatorRequestExpires(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	p.signal(operator(WrapupSoft, "operator wants a report"))
	if r := p.row(WindowManual); r.ExpiresAt != nil {
		t.Fatalf("an untimed operator request expires: %+v", r)
	}
	until := p.now.Add(30 * time.Second)
	sig := operator(WrapupHard, "shutting down")
	sig.ResetsAt = &until
	p.signal(sig)
	if r := p.row(WindowManual); r.ExpiresAt == nil || !r.ExpiresAt.Equal(until) {
		t.Fatalf("a timed operator request = %+v, want it to expire at its resets_at", r)
	}
	p.now = until.Add(time.Second)
	if w := p.effective(); w.Level != WrapupNone {
		t.Errorf("after the timed request = %+v", w)
	}
}

func TestWrapupOperatorClearSuppressesAutomatic(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	resets := p.now.Add(time.Hour)
	p.signal(auto(WrapupHard, WindowFiveHour, "near", &resets))
	p.signal(auto(WrapupSoft, WindowBudget, "budget near", nil))
	p.signal(operator(WrapupSoft, "operator"))

	p.signal(operator(WrapupNone, ""))
	if w := p.effective(); w.Level != WrapupNone || len(w.Windows) != 0 {
		t.Fatalf("after an operator clear = %+v", w)
	}
	if r := p.row(WindowFiveHour); !r.SuppressedUntil.Equal(resets) {
		t.Errorf("five_hour suppressed until %v, want resets_at %v", r.SuppressedUntil, resets)
	}
	if r := p.row(WindowBudget); !r.SuppressedUntil.Equal(p.now.Add(WrapupStaleAfter)) {
		t.Errorf("budget suppressed until %v, want now + %s", r.SuppressedUntil, WrapupStaleAfter)
	}

	p.now = p.now.Add(10 * time.Minute)
	if writes := p.signal(auto(WrapupHard, WindowFiveHour, "near", &resets)); len(writes) != 0 {
		t.Errorf("a suppressed window took a signal: %+v", writes)
	}
	p.now = resets.Add(time.Second)
	p.signal(auto(WrapupSoft, WindowFiveHour, "near again", at(p.now.Add(5*time.Hour))))
	if w := p.effective(); w.Level != WrapupSoft || p.row(WindowFiveHour).SuppressedUntil != nil {
		t.Errorf("after the suppression = %+v", w)
	}
}

func TestWrapupAgentAuthority(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	p.signal(operator(WrapupSoft, "operator stop"))

	if writes := p.signal(agent(WrapupSoft, "me too", "agent a")); len(writes) != 0 {
		t.Errorf("an agent's equal request changed the operator's state: %+v", writes)
	}
	p.signal(agent(WrapupHard, "limit is close", "agent a"))
	r := p.row(WindowManual)
	if r.Level != WrapupHard || r.ByAgent || r.Reason != "operator stop" || r.ExpiresAt != nil {
		t.Errorf("an agent's raise = %+v, want hard but still the operator's", r)
	}
	if _, err := PlanWrapup(p.rows, agent(WrapupNone, "", "agent a"), p.now); !errors.Is(err, ErrWrapupNotYours) {
		t.Errorf("an agent cleared the operator's wrap-up: %v", err)
	}

	p.signal(operator(WrapupNone, ""))
	p.signal(auto(WrapupSoft, WindowFiveHour, "near", at(p.now.Add(time.Hour))))
	if _, err := PlanWrapup(p.rows, agent(WrapupNone, "", "agent a"), p.now); !errors.Is(err, ErrWrapupNotYours) {
		t.Errorf("an agent cleared an automatic wrap-up: %v", err)
	}
}

func TestWrapupAgentRequestsExpireAndNeverLower(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	p.signal(agent(WrapupHard, "context is running out", "agent a"))
	r := p.row(WindowManual)
	if !r.ByAgent || r.ExpiresAt == nil || !r.ExpiresAt.Equal(p.now.Add(AgentWrapupTTL)) {
		t.Fatalf("agent request = %+v, want an expiry %s out", r, AgentWrapupTTL)
	}
	p.signal(agent(WrapupSoft, "just soft", "agent b"))
	if r := p.row(WindowManual); r.Level != WrapupHard {
		t.Errorf("an agent lowered another's request: %+v", r)
	}
	p.now = p.now.Add(AgentWrapupTTL + time.Minute)
	if w := p.effective(); w.Level != WrapupNone {
		t.Errorf("an agent's request outlived its TTL: %+v", w)
	}

	p.signal(agent(WrapupSoft, "again", "agent a"))
	p.signal(agent(WrapupNone, "", "agent b"))
	if w := p.effective(); w.Level != WrapupNone || w.Last == nil || w.Last.EndedBy != "agent b" {
		t.Errorf("an agent clearing an agent's request = %+v", w)
	}

	p.signal(operator(WrapupHard, "operator"))
	p.signal(operator(WrapupSoft, "operator, softer"))
	if r := p.row(WindowManual); r.Level != WrapupSoft || r.ExpiresAt != nil {
		t.Errorf("the operator lowering their own = %+v", r)
	}
	p.now = p.now.Add(30 * 24 * time.Hour)
	if w := p.effective(); w.Level != WrapupSoft {
		t.Errorf("an operator's wrap-up expired: %+v", w)
	}
}

func TestWrapupLastUsesTheRowClock(t *testing.T) {
	t.Parallel()
	p := newPlanner(t)
	p.signal(operator(WrapupSoft, "first"))
	p.signal(operator(WrapupNone, ""))
	p.now = p.now.Add(time.Hour)
	p.signal(auto(WrapupSoft, WindowFiveHour, "second", at(p.now.Add(time.Hour))))
	p.signal(auto(WrapupNone, WindowFiveHour, "", nil))
	if w := p.effective(); w.Last == nil || w.Last.Reason != "second" || w.Last.EndedBy != "runner" {
		t.Errorf("last = %+v, want the most recent end", w.Last)
	}
	p.now = p.now.Add(RecentWrapup + time.Minute)
	if w := p.effective(); w.Last != nil {
		t.Errorf("last after %s = %+v", RecentWrapup, w.Last)
	}
	if v, last := WrapupViews(p.effective()); v != nil || last != nil {
		t.Errorf("views = %+v, %+v", v, last)
	}
}

// Not parallel: these tests flip WrapupAutomatic.
func TestWrapupOptOutIgnoresAutomaticRows(t *testing.T) {
	p := newPlanner(t)
	p.signal(auto(WrapupHard, WindowFiveHour, "near", at(p.now.Add(time.Hour))))
	p.signal(agent(WrapupSoft, "agent stop", "agent a"))

	WrapupAutomatic = false
	t.Cleanup(func() { WrapupAutomatic = true })
	if w := p.effective(); w.Level != WrapupSoft || w.Window != WindowManual || len(w.Windows) != 1 {
		t.Errorf("with ARTEX_WRAPUP=off = %+v, want only the manual row", w)
	}
	if _, err := PlanWrapup(p.rows, agent(WrapupNone, "", "agent a"), p.now); err != nil {
		t.Errorf("an ignored automatic row blocked an agent's clear: %v", err)
	}
	m := newWrapupMockStore()
	if _, err := SignalWrapup(context.Background(), m, 1, auto(WrapupSoft, WindowFiveHour, "near", nil)); !errors.Is(err, ErrWrapupDisabled) || len(m.signals) != 0 {
		t.Errorf("automatic signal with ARTEX_WRAPUP=off: %v, %d stored", err, len(m.signals))
	}
	if w, err := SignalWrapup(context.Background(), m, 1, operator(WrapupSoft, "operator")); err != nil || w.Level != WrapupSoft {
		t.Errorf("manual signal with ARTEX_WRAPUP=off = %+v, %v", w, err)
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
	if sig.Level != WrapupSoft || sig.Window != WindowManual || !sig.ByAgent || sig.Source != "agent "+OwnerLabel("sess-a") {
		t.Errorf("request_wrapup signal = %+v", sig)
	}
	var ov Overview
	if r := run(t, reg, ctx, "graph_overview", `{}`); json.Unmarshal([]byte(r.Content), &ov) != nil || ov.Wrapup == nil ||
		ov.Wrapup.Reason != "operator wants a report" || len(ov.Wrapup.Windows) != 1 || ov.Wrapup.ExpiresAt == nil {
		t.Fatalf("graph_overview while wrapping up = %s", r.Content)
	}

	for _, in := range []string{`{"reason": "x", "level": "none"}`, `{"reason": "x", "level": "urgent"}`, `{"reason": "   "}`} {
		if r := run(t, reg, ctx, "request_wrapup", in); !r.IsError {
			t.Errorf("request_wrapup accepted %s: %s", in, r.Content)
		}
	}

	r = run(t, reg, ctx, "clear_wrapup", `{}`)
	var w Wrapup
	if r.IsError || json.Unmarshal([]byte(r.Content), &w) != nil || w.Level != WrapupNone || w.Last == nil || w.Last.Level != WrapupSoft {
		t.Fatalf("clear_wrapup = %s", r.Content)
	}
	ov = Overview{}
	if r := run(t, reg, ctx, "graph_overview", `{}`); json.Unmarshal([]byte(r.Content), &ov) != nil || ov.Wrapup != nil || ov.LastWrapup == nil || ov.LastWrapup.Level != WrapupSoft {
		t.Fatalf("graph_overview after clear = %s", r.Content)
	}

	if _, err := m.SetWrapup(ctx, 1, operator(WrapupHard, "operator stop")); err != nil {
		t.Fatal(err)
	}
	if r := run(t, reg, ctx, "clear_wrapup", `{}`); !r.IsError || !strings.Contains(r.Content, ErrWrapupNotYours.Error()) || !strings.Contains(r.Content, OriginWebUI) {
		t.Errorf("an agent clearing the operator's wrap-up = %q", r.Content)
	}
	if w, _ := CurrentWrapup(ctx, m, 1); w.Level != WrapupHard {
		t.Errorf("after a refused clear = %+v", w)
	}
}

type failingWrapupStore struct{ *wrapupMockStore }

func (failingWrapupStore) GetWrapup(context.Context, int64) (*WrapupRows, error) {
	return nil, errors.New("db down")
}

func TestGraphOverviewFailsOpenOnWrapupErrors(t *testing.T) {
	t.Parallel()
	reg := wrapupRegistry(failingWrapupStore{newWrapupMockStore()})
	r := run(t, reg, context.Background(), "graph_overview", `{}`)
	if r.IsError || strings.Contains(r.Content, `"wrapup"`) {
		t.Errorf("graph_overview with a wrap-up read error = %q", r.Content)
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

	m.rows = []WrapupRow{{Window: WindowFiveHour, Level: WrapupSoft, Reason: "near"}}
	if r := run(t, reg, ctx, "add_intent", `{"summary": "test the login form"}`); r.IsError {
		t.Errorf("add_intent at soft: %s", r.Content)
	}

	m.rows[0].Level = WrapupHard
	for name, in := range map[string]string{
		"start_intent": `{"node_id": 13}`,
		"add_intent":   `{"summary": "test the search form"}`,
	} {
		if r := run(t, reg, ctx, name, in); !r.IsError || r.Content != WrapupRefusal {
			t.Errorf("%s at hard = %q, want the wrap-up refusal", name, r.Content)
		}
	}
	if r := run(t, reg, ctx, "start_intent", `{"node_id": 10}`); r.Content != WrapupRefusal {
		t.Errorf("renewing a held claim at hard = %q", r.Content)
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
