package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBashScopeHook(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Artex-Runner-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body struct{ Targets []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = body.Targets
		denied := []map[string]string{}
		for _, tg := range body.Targets {
			if !strings.HasPrefix(tg, "10.0.20.") {
				denied = append(denied, map[string]string{"target": tg, "reason": "target does not match any scope rule"})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"denied": denied})
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(event string, url string) (int, string) {
		var stderr bytes.Buffer
		code := runBashScopeHook(strings.NewReader(event), &stderr, url, tokenFile, "")
		return code, stderr.String()
	}
	bash := func(cmd string) string {
		b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": cmd}})
		return string(b)
	}

	if code, _ := run(bash("ip route"), srv.URL); code != 0 {
		t.Errorf("a command without targets = %d", code)
	}
	if code, msg := run(bash("nmap -sn 10.0.20.0/24"), srv.URL); code != 0 || !slices.Equal(got, []string{"10.0.20.0", "10.0.20.255"}) {
		t.Errorf("in scope = %d %q, sent %v", code, msg, got)
	}
	if code, msg := run(bash("nmap -sn 10.0.30.0/24"), srv.URL); code != 2 || !strings.Contains(msg, "10.0.30.0") || !strings.Contains(msg, "Scope tab") {
		t.Errorf("out of scope = %d %q", code, msg)
	}
	if code, msg := run(bash("curl http://10.0.20.5/"), "http://127.0.0.1:1/runner/scope"); code != 2 || !strings.Contains(msg, "could not check") {
		t.Errorf("gate down = %d %q, want a fail-closed block", code, msg)
	}
	if code, _ := run(`{"tool_name":"Read","tool_input":{}}`, srv.URL); code != 0 {
		t.Errorf("another tool = %d", code)
	}
	if code, _ := run("not json", srv.URL); code != 2 {
		t.Errorf("bad input = %d", code)
	}
}

func TestDropEnv(t *testing.T) {
	in := []string{"PATH=/usr/bin", "ARTEX_PG=postgres://u:p@db/x", "ARTEX_CREDENTIAL_KEY=k", "ANTHROPIC_API_KEY=s", "CLAUDE_CODE_OAUTH_TOKEN=o", "AWS_SECRET_ACCESS_KEY=a", "LANG=C", "NMAP_PRIVILEGED=1"}
	if got := dropEnv(in); !slices.Equal(got, []string{"PATH=/usr/bin", "LANG=C", "NMAP_PRIVILEGED=1"}) {
		t.Errorf("dropEnv = %v", got)
	}
}

func TestBashScopeHookHonorsBlock(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_ = json.NewEncoder(w).Encode(map[string]any{"blocked": "Blocked: wait for usage", "denied": []any{}})
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := runBashScopeHook(strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"ip route"}}`), &stderr, srv.URL, tokenFile, "conv-1")
	if code != 2 || !strings.Contains(stderr.String(), "wait for usage") {
		t.Errorf("blocked = %d %q", code, stderr.String())
	}
	if sent["conversation"] != "conv-1" {
		t.Errorf("request = %v, want the conversation even without targets", sent)
	}
}
