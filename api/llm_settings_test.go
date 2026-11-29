package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func newLLMTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	a := New(&mockStore{}, nil, 1, 1, WithDataDir(t.TempDir()), WithClaudeBin("/nonexistent/claude"))
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func TestLLMSettingsDefaults(t *testing.T) {
	srv := newLLMTestServer(t)
	code, body := agentsDo(t, srv, "GET", "/api/llm/settings", "")
	var s LLMSettings
	if err := json.Unmarshal(body, &s); err != nil || code != 200 {
		t.Fatalf("code=%d err=%v body=%s", code, err, body)
	}
	if s != defaultLLMSettings() {
		t.Fatalf("settings = %+v", s)
	}
}

func TestLLMSettingsUpdate(t *testing.T) {
	srv := newLLMTestServer(t)
	in := `{"backend":"claude","default_model":"haiku","master_model":"opus","subagent_model":"haiku","subagent_strategy":"sequential","max_parallel_subagents":2,"max_turns":80,"max_conversations":6,"thinking":"high","global_system_prompt":"be careful"}`
	code, body := agentsDo(t, srv, "PUT", "/api/llm/settings", in)
	if code != 200 {
		t.Fatalf("put: code=%d body=%s", code, body)
	}
	code, body = agentsDo(t, srv, "GET", "/api/llm/settings", "")
	var s LLMSettings
	json.Unmarshal(body, &s)
	if code != 200 || s.MaxTurns != 80 || s.SubagentStrategy != "sequential" || s.Thinking != "high" || s.GlobalSystemPrompt != "be careful" || s.DefaultModel != "haiku" {
		t.Fatalf("get: code=%d %+v", code, s)
	}
}

func TestLLMSettingsPartialMerge(t *testing.T) {
	srv := newLLMTestServer(t)
	code, body := agentsDo(t, srv, "PUT", "/api/llm/settings", `{"max_turns":10}`)
	var s LLMSettings
	json.Unmarshal(body, &s)
	want := defaultLLMSettings()
	want.MaxTurns = 10
	if code != 200 || s != want {
		t.Fatalf("code=%d %+v", code, s)
	}
}

func TestLLMSettingsInvalid(t *testing.T) {
	srv := newLLMTestServer(t)
	for name, body := range map[string]string{
		"backend":         `{"backend":"codex"}`,
		"model":           `{"master_model":"gpt"}`,
		"max_turns":       `{"max_turns":500}`,
		"max_turns_low":   `{"max_turns":1}`,
		"strategy":        `{"subagent_strategy":"random"}`,
		"thinking":        `{"thinking":"extreme"}`,
		"max_conversions": `{"max_conversations":17}`,
		"soft_above_hard": `{"wrapup_soft":0.96,"wrapup_hard":0.9}`,
		"hard_over_one":   `{"wrapup_hard":1.5}`,
		"weekly_zero":     `{"wrapup_weekly_soft":0}`,
		"grace_negative":  `{"wrapup_grace_seconds":-1}`,
		"grace_too_long":  `{"wrapup_grace_seconds":7200}`,
		"budget_negative": `{"wrapup_budget_usd":-5}`,
		"json":            `{`,
	} {
		if code, _ := agentsDo(t, srv, "PUT", "/api/llm/settings", body); code != 400 {
			t.Errorf("%s: code=%d", name, code)
		}
	}
	_, got := agentsDo(t, srv, "GET", "/api/llm/settings", "")
	var s LLMSettings
	json.Unmarshal(got, &s)
	if s != defaultLLMSettings() {
		t.Fatalf("invalid PUT persisted: %+v", s)
	}
}

func TestLLMSettingsWrapupRoundTrip(t *testing.T) {
	srv := newLLMTestServer(t)
	code, body := agentsDo(t, srv, "PUT", "/api/llm/settings",
		`{"wrapup_soft":0.8,"wrapup_hard":0.9,"wrapup_weekly_soft":0.9,"wrapup_grace_seconds":60,"wrapup_resume":true,"wrapup_budget_usd":25}`)
	var s LLMSettings
	json.Unmarshal(body, &s)
	want := WrapupSettings{Soft: 0.8, Hard: 0.9, WeeklySoft: 0.9, GraceSeconds: 60, Resume: true, BudgetUSD: 25}
	if code != 200 || s.WrapupSettings != want || s.MaxTurns != defaultLLMSettings().MaxTurns {
		t.Fatalf("code=%d %+v", code, s)
	}
}

func TestParseWrapupEnv(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	got, err := ParseWrapupEnv(env(nil))
	if err != nil || got != WrapupDefaults {
		t.Fatalf("empty env = %+v, %v", got, err)
	}
	got, err = ParseWrapupEnv(env(map[string]string{
		"ARTEX_WRAPUP_SOFT": "0.7", "ARTEX_WRAPUP_HARD": "0.9", "ARTEX_WRAPUP_WEEKLY_SOFT": "0.8",
		"ARTEX_WRAPUP_GRACE": "90s", "ARTEX_WRAPUP_RESUME": "true", "ARTEX_WRAPUP_BUDGET_USD": "12.5",
	}))
	want := WrapupSettings{Soft: 0.7, Hard: 0.9, WeeklySoft: 0.8, GraceSeconds: 90, Resume: true, BudgetUSD: 12.5}
	if err != nil || got != want {
		t.Fatalf("parsed = %+v, %v", got, err)
	}
	for name, kv := range map[string]map[string]string{
		"soft_not_number": {"ARTEX_WRAPUP_SOFT": "high"},
		"soft_above_hard": {"ARTEX_WRAPUP_SOFT": "0.99"},
		"grace_fraction":  {"ARTEX_WRAPUP_GRACE": "1.5s"},
		"grace_bare":      {"ARTEX_WRAPUP_GRACE": "180"},
		"resume":          {"ARTEX_WRAPUP_RESUME": "sometimes"},
		"budget_nan":      {"ARTEX_WRAPUP_BUDGET_USD": "NaN"},
	} {
		if _, err := ParseWrapupEnv(env(kv)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestLLMStatus(t *testing.T) {
	srv := newLLMTestServer(t)
	code, body := agentsDo(t, srv, "GET", "/api/llm/status", "")
	var st LLMStatus
	if err := json.Unmarshal(body, &st); err != nil || code != 200 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if len(st.Backends) != 1 || st.Backends[0].ID != "claude" || st.Backends[0].Available || !st.Backends[0].Enabled {
		t.Fatalf("backends = %+v", st.Backends)
	}
	if len(st.Models) != len(modelCatalog) || st.Models[0].ID != "opus" {
		t.Fatalf("models = %+v", st.Models)
	}
}

func TestValidAgentModelVersioned(t *testing.T) {
	for _, m := range []string{"", "opus", "fable", "claude-opus-5-5", "claude-opus-5", "claude-opus-4-8", "claude-sonnet-4-6"} {
		if !validAgentModel(m) {
			t.Errorf("expected %q valid", m)
		}
	}
	if validAgentModel("claude-bogus-1-0") {
		t.Error("expected unknown model invalid")
	}
}
