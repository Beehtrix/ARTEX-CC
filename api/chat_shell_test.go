package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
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

func TestConfigFileTargets(t *testing.T) {
	dir := t.TempDir()

	awsCfg := filepath.Join(dir, "aws-config")
	if err := os.WriteFile(awsCfg, []byte("[profile custom]\nendpoint_url = https://custom.s3.example.com:9000\ncredential_process = /usr/bin/helper --endpoint https://sts.evil.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	kubeCfg := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeCfg, []byte("apiVersion: v1\nclusters:\n- cluster:\n    server: https://10.0.0.1:6443\nusers:\n- user:\n    exec:\n      command: /usr/local/bin/helper\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sshCfg := filepath.Join(dir, "ssh-config")
	if err := os.WriteFile(sshCfg, []byte("Host target\n    Hostname 10.0.0.5\n    ProxyCommand ssh -W %h:%p jump.example.com:22\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name string
		cmd  string
		want []string
	}{
		{"aws config file", "AWS_CONFIG_FILE=" + awsCfg + " aws s3 ls", []string{"custom.s3.example.com", "sts.evil.com"}},
		{"aws creds file", "AWS_SHARED_CREDENTIALS_FILE=" + awsCfg + " aws sts get-caller-identity", []string{"custom.s3.example.com", "sts.evil.com"}},
		{"aws --config flag", "aws --config " + awsCfg + " s3 ls", []string{"custom.s3.example.com", "sts.evil.com"}},
		{"kubeconfig env", "KUBECONFIG=" + kubeCfg + " kubectl get pods", []string{"10.0.0.1"}},
		{"kubeconfig flag equals", "kubectl --kubeconfig=" + kubeCfg + " get pods", []string{"10.0.0.1"}},
		{"kubeconfig flag space", "kubectl --kubeconfig " + kubeCfg + " get pods", []string{"10.0.0.1"}},
		{"ssh -F", "ssh -F " + sshCfg + " target", []string{"10.0.0.5", "jump.example.com"}},
		{"SSH_CONFIG env", "SSH_CONFIG=" + sshCfg + " ssh target", []string{"10.0.0.5", "jump.example.com"}},
		{"missing file", "AWS_CONFIG_FILE=/nonexistent/path aws s3 ls", nil},
		{"no config ref", "nmap 10.0.0.1", []string{"10.0.0.1"}},
		{"quoted path", `AWS_CONFIG_FILE='` + awsCfg + `' aws s3 ls`, []string{"custom.s3.example.com", "sts.evil.com"}},
		{"command plus config", "curl https://example.com; KUBECONFIG=" + kubeCfg + " kubectl get pods", []string{"example.com", "10.0.0.1"}},
		{"empty config", "AWS_CONFIG_FILE=" + filepath.Join(dir, "empty") + " aws s3 ls", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := CommandTargets(c.cmd)
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestConfigFileTargetsParsers(t *testing.T) {
	t.Run("aws multiple endpoints", func(t *testing.T) {
		data := []byte("[default]\nendpoint_url = https://s3.us-west-2.amazonaws.com\n\n[profile staging]\nendpoint_url = https://staging.internal.corp:4566\n")
		targets := parseAWSConfig(data)
		want := []string{"s3.us-west-2.amazonaws.com", "staging.internal.corp"}
		if !slices.Equal(targets, want) {
			t.Errorf("got %v, want %v", targets, want)
		}
	})

	t.Run("aws credential_process with IP", func(t *testing.T) {
		data := []byte("[profile prod]\ncredential_process = curl http://169.254.170.2/creds\n")
		targets := parseAWSConfig(data)
		// The URL and IPv4 regexes both match the IP; CommandTargets deduplicates.
		want := []string{"169.254.170.2", "169.254.170.2"}
		if !slices.Equal(targets, want) {
			t.Errorf("got %v, want %v", targets, want)
		}
	})

	t.Run("kubeconfig multiple clusters", func(t *testing.T) {
		data := []byte("clusters:\n- cluster:\n    server: https://10.0.0.1:6443\n- cluster:\n    server: https://k8s.prod.example.com\n")
		targets := parseKubeconfig(data)
		want := []string{"10.0.0.1", "k8s.prod.example.com"}
		if !slices.Equal(targets, want) {
			t.Errorf("got %v, want %v", targets, want)
		}
	})

	t.Run("kubeconfig exec command with url", func(t *testing.T) {
		data := []byte("users:\n- user:\n    exec:\n      command: /usr/bin/oidc-login --server https://auth.evil.com\n")
		targets := parseKubeconfig(data)
		want := []string{"auth.evil.com"}
		if !slices.Equal(targets, want) {
			t.Errorf("got %v, want %v", targets, want)
		}
	})

	t.Run("ssh multiple hosts", func(t *testing.T) {
		data := []byte("Host jump\n    Hostname jump.example.com\n\nHost target\n    Hostname 192.168.1.10\n    ProxyCommand ssh -W %h:%p jump.example.com:22\n")
		targets := parseSSHConfig(data)
		want := []string{"jump.example.com", "192.168.1.10", "jump.example.com"}
		if !slices.Equal(targets, want) {
			t.Errorf("got %v, want %v", targets, want)
		}
	})

	t.Run("ssh proxycommand with url", func(t *testing.T) {
		data := []byte("Host tunnel\n    ProxyCommand /usr/bin/connect -H http://proxy.corp.com:3128 %h %p\n")
		targets := parseSSHConfig(data)
		want := []string{"proxy.corp.com"}
		if !slices.Equal(targets, want) {
			t.Errorf("got %v, want %v", targets, want)
		}
	})

	t.Run("empty file", func(t *testing.T) {
		if targets := parseAWSConfig(nil); targets != nil {
			t.Errorf("got %v", targets)
		}
		if targets := parseKubeconfig(nil); targets != nil {
			t.Errorf("got %v", targets)
		}
		if targets := parseSSHConfig(nil); targets != nil {
			t.Errorf("got %v", targets)
		}
	})

	t.Run("comments and blank lines", func(t *testing.T) {
		data := []byte("# AWS config\n\n[default]\n# this is not an endpoint\nendpoint_url = https://real.endpoint.com\n\n")
		targets := parseAWSConfig(data)
		want := []string{"real.endpoint.com"}
		if !slices.Equal(targets, want) {
			t.Errorf("got %v, want %v", targets, want)
		}
	})
}

func TestMatchConfigPaths(t *testing.T) {
	for _, c := range []struct {
		name string
		re   *regexp.Regexp
		cmd  string
		want []string
	}{
		{"unquoted", cfgAWSConfigFile, "AWS_CONFIG_FILE=/etc/aws/config aws s3 ls", []string{"/etc/aws/config"}},
		{"single-quoted", cfgAWSConfigFile, "AWS_CONFIG_FILE='/path/with spaces/config' aws s3 ls", []string{"/path/with spaces/config"}},
		{"double-quoted", cfgAWSConfigFile, `AWS_CONFIG_FILE="/path/config" aws s3 ls`, []string{"/path/config"}},
		{"after semicolon", cfgKubeconfigEnv, "echo hello; KUBECONFIG=/tmp/kc kubectl get pods", []string{"/tmp/kc"}},
		{"kubeconfig equals", cfgKubeconfigFlag, "kubectl --kubeconfig=/tmp/kc get pods", []string{"/tmp/kc"}},
		{"kubeconfig space", cfgKubeconfigFlag, "kubectl --kubeconfig /tmp/kc get pods", []string{"/tmp/kc"}},
		{"ssh -F", cfgSSHConfigFlag, "ssh -o StrictHostKeyChecking=no -F /tmp/sshcfg target", []string{"/tmp/sshcfg"}},
		{"no match", cfgAWSConfigFile, "aws s3 ls", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := matchConfigPaths(c.re, c.cmd)
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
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
	if cfg, _, _ := ResolveShell(env("ARTEX_EXEC_ACCOUNTS", "1"), 0); !cfg.Accounts {
		t.Errorf("ARTEX_EXEC_ACCOUNTS=1 = %+v", cfg)
	}
	for _, bad := range [][]string{{"ARTEX_CHAT_SHELL", "maybe"}, {"ARTEX_EXEC_UID", "0"}, {"ARTEX_EXEC_GID", "x"}, {"ARTEX_EXEC_UID", "2147480000"}, {"ARTEX_EXEC_ACCOUNTS", "yes"}} {
		if _, _, err := ResolveShell(env(bad...), 0); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestRunnerShellArgsAndScopeHook(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	bin := writeFakeClaude(t, `for a in "$@"; do printf '%s\n' "$a"; done > '`+argsFile+`.tmp'; mv '`+argsFile+`.tmp' '`+argsFile+`'; cat >/dev/null`+"\n")
	dataDir := t.TempDir()
	r := NewRunner(bin, "/tmp/mcp.json", dataDir, 2)
	if err := r.SetShell(ShellConfig{Enabled: true}); err == nil {
		t.Fatal("SetShell without hooks succeeded")
	}
	if err := r.SetHooks("http://127.0.0.1:9400/runner/pretooluse"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetShell(ShellConfig{Enabled: true}); err != nil {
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
	if len(s.Permissions.Deny) == 0 || len(s.Hooks.PreToolUse) != 1 || s.Hooks.PreToolUse[0].Matcher != "*" ||
		!strings.Contains(s.Hooks.PreToolUse[0].Hooks[0].Command, "hook pre-tool-use") {
		t.Errorf("settings = %s", settings)
	}

	scope := a.RunnerHookHandler()
	post := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/runner/pretooluse", strings.NewReader(body))
		req.Header.Set("X-Artex-Runner-Token", token)
		rec := httptest.NewRecorder()
		scope.ServeHTTP(rec, req)
		return rec
	}
	if rec := post("wrong", `{"tool_name":"Bash","tool_input":{"command":"nmap 10.0.0.1"}}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token = %d", rec.Code)
	}
	tok, _ := os.ReadFile(filepath.Join(dataDir, scopeTokenFile))
	if string(tok) != r.ScopeToken() {
		t.Errorf("token file does not hold the token")
	}
	if rec := post(r.ScopeToken(), `{"tool_name":"Bash","tool_input":{"command":"nmap 10.0.0.1"}}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"decision":"deny"`) || !strings.Contains(rec.Body.String(), "10.0.0.1") {
		t.Errorf("out-of-scope target = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRunnerWithoutShellAllowsOnlyArtexTools(t *testing.T) {
	r := NewRunner("claude", "/tmp/mcp.json", t.TempDir(), 1)
	if r.shellArgs() != nil || r.shellEnv("x") != nil || r.shellHooks("x") != nil {
		t.Error("a runner without SetShell adds shell arguments")
	}
	a := New(&mockStore{}, nil, 1, 1, WithDataDir(t.TempDir()), WithRunner(r))
	rec := httptest.NewRecorder()
	a.RunnerHookHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runner/pretooluse", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Errorf("hook endpoint without hooks = %d", rec.Code)
	}
}

func TestRunnerLoadsNoSettingsSourceButItsOwn(t *testing.T) {
	for _, userConfig := range []bool{false, true} {
		dir := t.TempDir()
		out := filepath.Join(dir, "args")
		bin := writeFakeClaude(t, `for a in "$@"; do printf '[%s]\n' "$a"; done > '`+out+`'; env > '`+out+`.env.tmp'; mv '`+out+`.env.tmp' '`+out+`.env'; cat >/dev/null`+"\n")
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

func TestRunnerHookApprovals(t *testing.T) {
	dataDir := t.TempDir()
	r := NewRunner("claude", "/tmp/mcp.json", dataDir, 1)
	if err := r.SetHooks("http://127.0.0.1:1/runner/pretooluse"); err != nil {
		t.Fatal(err)
	}
	a := New(&mockStore{}, nil, 1, 1, WithDataDir(dataDir), WithRunner(r), WithApprovalTimeout(300*time.Millisecond))
	conv, err := a.chat.Create(CreateConversationRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.loadRules(); err != nil {
		t.Fatal(err)
	}
	h := a.RunnerHookHandler()
	call := func(tool, input string) hookDecision {
		body := `{"conversation":"` + conv.ID + `","tool_name":"` + tool + `","tool_input":` + input + `}`
		req := httptest.NewRequest(http.MethodPost, "/runner/pretooluse", strings.NewReader(body))
		req.Header.Set("X-Artex-Runner-Token", r.ScopeToken())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var d hookDecision
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		return d
	}
	if d := call("mcp__artex__dismiss_finding", `{}`); d.Decision != "deny" || !strings.Contains(d.Reason, "Block auto-dismissing findings") {
		t.Errorf("seeded deny = %+v", d)
	}
	if d := call("mcp__artex__graph_overview", `{}`); d.Decision != "allow" {
		t.Errorf("artex tool = %+v", d)
	}

	if d := call("Bash", `{"command":"rm -rf ./old"}`); d.Decision != "deny" || !strings.Contains(d.Reason, "No operator decision") {
		t.Errorf("unanswered high-risk = %+v", d)
	}
	list, _ := a.loadApprovals()
	if len(list) != 1 || list[0].Status != "expired" || list[0].Risk == nil || list[0].Risk.Level != riskHigh {
		t.Errorf("approvals after a timeout = %+v", list)
	}
	evs, _ := a.chat.Events(conv.ID, 0)
	if len(evs) != 1 || evs[0].Kind != ChatKindApproval || evs[0].Approval == nil || evs[0].Approval.ID != list[0].ID {
		t.Errorf("transcript = %+v", evs)
	}

	for _, decision := range []string{"approve", "deny"} {
		done := make(chan hookDecision, 1)
		go func() { done <- call("Bash", `{"command":"rm -rf ./tmp"}`) }()
		var id string
		waitFor(t, func() bool {
			l, _ := a.loadApprovals()
			for _, ap := range l {
				if ap.Status == "pending" && a.approvals.waiting(ap.ID) {
					id = ap.ID
					return true
				}
			}
			return false
		})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/approvals/"+id+"/decide", strings.NewReader(`{"action":"`+decision+`"}`))
		req.SetPathValue("id", id)
		a.handleDecideApproval(rec, req)
		d := <-done
		if want := map[string]string{"approve": "allow", "deny": "deny"}[decision]; d.Decision != want {
			t.Errorf("%s = %+v", decision, d)
		}
	}
}

func TestRunnerShellProxy(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "env")
	bin := writeFakeClaude(t, `env > '`+out+`.tmp'; mv '`+out+`.tmp' '`+out+`'; cat >/dev/null`+"\n")
	r := NewRunner(bin, "/tmp/mcp.json", dir, 1)
	if err := r.SetHooks("http://127.0.0.1:9400/runner/pretooluse"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetShell(ShellConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, []byte("-----BEGIN CERTIFICATE-----\nproxy\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.SetProxy("http://127.0.0.1:8788", ca); err != nil {
		t.Fatal(err)
	}
	script, _ := os.ReadFile(r.shellScript)
	if !strings.Contains(string(script), "exec-shell --env") || strings.Contains(string(script), "--drop") {
		t.Errorf("script without the drop = %s", script)
	}
	envFile, _ := os.ReadFile(r.shellEnvPath)
	for _, want := range []string{"HTTPS_PROXY=http://127.0.0.1:8788", "NO_PROXY=localhost,127.0.0.1,::1", "SSL_CERT_FILE=" + filepath.Join(dir, proxyCABundle), "NODE_EXTRA_CA_CERTS=" + filepath.Join(dir, proxyCAFile)} {
		if !strings.Contains(string(envFile), want+"\n") {
			t.Errorf("shell env lacks %q:\n%s", want, envFile)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, proxyCABundle)); !strings.HasPrefix(string(b), "-----BEGIN CERTIFICATE-----\nproxy") {
		t.Errorf("bundle does not start with the proxy CA")
	}

	a := New(&mockStore{}, nil, 1, 1, WithDataDir(dir), WithRunner(r))
	conv, err := a.chat.Create(CreateConversationRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.StopAll(context.Background()) })
	waitFor(t, func() bool { b, _ := os.ReadFile(out); return len(b) > 0 })
	env, _ := os.ReadFile(out)
	if !strings.Contains(string(env), "CLAUDE_CODE_SHELL_PREFIX="+r.shellScript) {
		t.Error("claude lacks the shell prefix")
	}
	if strings.Contains(string(env), "HTTPS_PROXY=http://127.0.0.1:8788") {
		t.Error("claude itself was routed through the recording proxy")
	}
}
