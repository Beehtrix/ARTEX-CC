package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func getLLM(t *testing.T, srv *httptest.Server) llmSettingsResponse {
	t.Helper()
	_, body := agentsDo(t, srv, "GET", "/api/llm/settings", "")
	var out llmSettingsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func putLLM(t *testing.T, srv *httptest.Server, body any) (int, llmSettingsResponse) {
	t.Helper()
	data, _ := json.Marshal(body)
	code, resp := agentsDo(t, srv, "PUT", "/api/llm/settings", string(data))
	var out llmSettingsResponse
	json.Unmarshal(resp, &out)
	return code, out
}

func withWrapupDefaults(t *testing.T, w WrapupSettings) {
	old := WrapupDefaults
	WrapupDefaults = w
	t.Cleanup(func() { WrapupDefaults = old })
}

func TestLLMSettingsSavingDoesNotPinWrapup(t *testing.T) {
	srv := newLLMTestServer(t)
	s := getLLM(t, srv).LLMSettings
	s.MaxTurns = 80
	if code, out := putLLM(t, srv, s); code != 200 || len(out.WrapupSaved) != 0 {
		t.Fatalf("saving max_turns: code=%d saved=%v", code, out.WrapupSaved)
	}
	env := WrapupDefaults
	env.Soft, env.GraceSeconds = 0.7, 60
	withWrapupDefaults(t, env)
	got := getLLM(t, srv)
	if got.MaxTurns != 80 || got.WrapupSettings != env {
		t.Fatalf("after an env change: %+v", got)
	}
}

func TestLLMSettingsWrapupFieldsSaveAndUnset(t *testing.T) {
	srv := newLLMTestServer(t)
	s := getLLM(t, srv).LLMSettings
	s.Soft = 0.8
	code, out := putLLM(t, srv, s)
	if code != 200 || !slices.Equal(out.WrapupSaved, []string{"wrapup_soft"}) || out.Soft != 0.8 {
		t.Fatalf("saving a changed soft: code=%d %+v", code, out)
	}

	env := WrapupDefaults
	env.Soft = 0.6
	withWrapupDefaults(t, env)
	s.MaxTurns = 70
	if _, out := putLLM(t, srv, s); out.Soft != 0.8 || !slices.Equal(out.WrapupSaved, []string{"wrapup_soft"}) {
		t.Fatalf("a saved field followed the env: %+v", out)
	}
	if _, out := putLLM(t, srv, map[string]any{"max_turns": 60}); out.Soft != 0.8 {
		t.Fatalf("leaving a saved field out dropped it: %+v", out)
	}
	if _, out := putLLM(t, srv, map[string]any{"wrapup_soft": nil}); out.Soft != 0.6 || len(out.WrapupSaved) != 0 {
		t.Fatalf("null did not unset: %+v", out)
	}
}

func TestLLMSettingsGraceAtLeastOneSecond(t *testing.T) {
	srv := newLLMTestServer(t)
	if code, _ := agentsDo(t, srv, "PUT", "/api/llm/settings", `{"wrapup_grace_seconds":0}`); code != 400 {
		t.Errorf("grace 0: code=%d", code)
	}
	if _, err := ParseWrapupEnv(func(k string) string {
		if k == "ARTEX_WRAPUP_GRACE" {
			return "0s"
		}
		return ""
	}); err == nil {
		t.Error("ARTEX_WRAPUP_GRACE=0s accepted")
	}
}

func TestLLMSettingsInvalidFileIgnored(t *testing.T) {
	dir := t.TempDir()
	a := New(&mockStore{}, nil, 1, 1, WithDataDir(dir), WithClaudeBin("/nonexistent/claude"))
	if err := os.MkdirAll(filepath.Join(dir, "settings"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, llmSettingsPath), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"max_turns":77}`)
	if s := a.llmSettings(); s.MaxTurns != 77 {
		t.Fatalf("a valid llm.json was not read: %+v", s)
	}
	write(`{"max_turns":77,"wrapup_soft":0.99,"wrapup_hard":0.5}`)
	if s := a.llmSettings(); s != defaultLLMSettings() {
		t.Fatalf("an invalid llm.json was used: %+v", s)
	}
}
