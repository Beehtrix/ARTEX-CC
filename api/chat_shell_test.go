package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestCommandTargets(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want []string
	}{
		{"ip -br addr; ip route; cat /proc/net/route", nil},
		{"nmap -sn -n 10.0.20.0/24", []string{"10.0.20.0", "10.0.20.255"}},
		{"nmap -p 22 10.0.20.1-50 192.168.1.7", []string{"10.0.20.1", "10.0.20.50", "192.168.1.7"}},
		{"curl -s 'https://App.Example.com:8443/login?x=1' && nc db.internal.lan 5432", []string{"app.example.com"}},
		{"nc -zv db.internal.lan:5432", []string{"db.internal.lan"}},
		{"python3 -m http.server --bind 0.0.0.0 8000", nil},
		{"cat notes.txt run.py", nil},
		{"nmap 10.1.0.0/16", []string{"10.1.0.0", "10.1.255.255"}},
		{"ping -c1 1.2.3.4 1.2.3.4", []string{"1.2.3.4"}},
	} {
		if got := CommandTargets(c.cmd); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.cmd, got, c.want)
		}
	}
}

func TestResolveShell(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	linux := runtime.GOOS == "linux"
	cfg, warn, err := ResolveShell(env(), 0)
	if err != nil || cfg.Enabled != linux || cfg.Drop != linux || warn != "" || cfg.UID != DefaultExecID {
		t.Errorf("auto as root = %+v %q %v", cfg, warn, err)
	}
	if cfg, _, _ := ResolveShell(env(), 1000); cfg.Enabled {
		t.Errorf("auto as a user turned the shell on: %+v", cfg)
	}
	if cfg, warn, _ := ResolveShell(env("ARTEX_CHAT_SHELL", "on"), 1000); !cfg.Enabled || cfg.Drop || warn == "" {
		t.Errorf("on as a user = %+v %q, want on without the drop and a warning", cfg, warn)
	}
	if cfg, _, _ := ResolveShell(env("ARTEX_CHAT_SHELL", "off"), 0); cfg.Enabled {
		t.Errorf("off = %+v", cfg)
	}
	if cfg, _, _ := ResolveShell(env("ARTEX_EXEC_UID", "2000", "ARTEX_EXEC_GID", "3000"), 0); cfg.UID != 2000 || cfg.GID != 3000 {
		t.Errorf("ids = %+v", cfg)
	}
	for _, bad := range [][]string{{"ARTEX_CHAT_SHELL", "maybe"}, {"ARTEX_EXEC_UID", "0"}, {"ARTEX_EXEC_GID", "x"}} {
		if _, _, err := ResolveShell(env(bad...), 0); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestRunnerShellArgsAndScopeHook(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	bin := writeFakeClaude(t, `for a in "$@"; do printf '%s\n' "$a"; done > '`+argsFile+`'; cat >/dev/null`+"\n")
	dataDir := t.TempDir()
	r := NewRunner(bin, "/tmp/mcp.json", dataDir, 2)
	if err := r.SetShell(ShellConfig{Enabled: true, ScopeURL: "http://127.0.0.1:9400/runner/scope"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.StopAll(context.Background()) })
	a := New(&mockStore{}, nil, 1, 1, WithDataDir(dataDir), WithRunner(r))
	conv, err := a.chat.Create(CreateConversationRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { b, _ := os.ReadFile(argsFile); return len(b) > 0 })
	b, _ := os.ReadFile(argsFile)
	args := strings.Split(strings.TrimSpace(string(b)), "\n")
	i := slices.Index(args, "--allowedTools")
	if i < 0 || i+2 >= len(args) || args[i+1] != "mcp__artex__*" || args[i+2] != "Bash" {
		t.Fatalf("args = %v, want --allowedTools mcp__artex__* Bash", args)
	}
	settings, err := os.ReadFile(args[slices.Index(args, "--settings")+1])
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Permissions struct{ Deny []string } `json:"permissions"`
		Hooks       struct {
			PreToolUse []struct {
				Matcher string
				Hooks   []struct{ Type, Command string }
			}
		}
	}
	if err := json.Unmarshal(settings, &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Permissions.Deny) == 0 || len(s.Hooks.PreToolUse) != 1 || s.Hooks.PreToolUse[0].Matcher != "Bash" ||
		!strings.Contains(s.Hooks.PreToolUse[0].Hooks[0].Command, "hook bash-scope") {
		t.Errorf("settings = %s", settings)
	}

	scope := a.RunnerScopeHandler()
	post := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/runner/scope", strings.NewReader(body))
		req.Header.Set("X-Artex-Runner-Token", token)
		rec := httptest.NewRecorder()
		scope.ServeHTTP(rec, req)
		return rec
	}
	if rec := post("wrong", `{"targets":["10.0.0.1"]}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token = %d", rec.Code)
	}
	tok, _ := os.ReadFile(filepath.Join(dataDir, scopeTokenFile))
	if string(tok) != r.ScopeToken() {
		t.Errorf("token file does not hold the token")
	}
	if rec := post(r.ScopeToken(), `{"targets":["10.0.0.1"]}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"target":"10.0.0.1"`) {
		t.Errorf("out-of-scope target = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRunnerWithoutShellAllowsOnlyArtexTools(t *testing.T) {
	r := NewRunner("claude", "/tmp/mcp.json", t.TempDir(), 1)
	if r.shellArgs() != nil || r.shellEnv() != nil || r.shellHooks("x") != nil {
		t.Error("a runner without SetShell adds shell arguments")
	}
	a := New(&mockStore{}, nil, 1, 1, WithDataDir(t.TempDir()), WithRunner(r))
	rec := httptest.NewRecorder()
	a.RunnerScopeHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runner/scope", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Errorf("scope endpoint without a shell = %d", rec.Code)
	}
}

func TestRunnerLoadsNoSettingsSourceButItsOwn(t *testing.T) {
	for _, userConfig := range []bool{false, true} {
		dir := t.TempDir()
		out := filepath.Join(dir, "args")
		bin := writeFakeClaude(t, `for a in "$@"; do printf '[%s]\n' "$a"; done > '`+out+`'; env > '`+out+`.env'; cat >/dev/null`+"\n")
		r := NewRunner(bin, "/tmp/mcp.json", dir, 1)
		r.SetUserConfig(userConfig)
		a := New(&mockStore{}, nil, 1, 1, WithDataDir(dir), WithRunner(r))
		conv, err := a.chat.Create(CreateConversationRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { b, _ := os.ReadFile(out + ".env"); return len(b) > 0 })
		r.StopAll(context.Background())
		args, _ := os.ReadFile(out)
		env, _ := os.ReadFile(out + ".env")
		isolated := strings.Contains(string(args), "[--setting-sources]\n[]\n") && strings.Contains(string(args), "[--disable-slash-commands]") &&
			strings.Contains(string(env), "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1")
		user := strings.Contains(string(args), "[--setting-sources]\n[user]\n") && !strings.Contains(string(env), "CLAUDE_CODE_DISABLE_CLAUDE_MDS")
		if userConfig && !user || !userConfig && !isolated {
			t.Errorf("userConfig=%v: args %s", userConfig, args)
		}
	}
}
