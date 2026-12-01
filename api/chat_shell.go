package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

// Values of ARTEX_CHAT_SHELL.
const (
	ShellAuto = "auto"
	ShellOn   = "on"
	ShellOff  = "off"
)

// DefaultExecID is the uid and gid Bash commands run as when the runner can
// drop privileges. It is a number, not an account: the kernel accepts any.
const DefaultExecID = 10001

// ShellConfig is how the runner gives conversations a Bash tool.
type ShellConfig struct {
	Enabled bool
	// Drop runs every Bash command, and the scope hook, as UID and GID
	// instead of the server's user, so a command cannot read the data
	// directory's secrets or the claude login.
	Drop     bool
	UID, GID int
}

// ResolveShell reads ARTEX_CHAT_SHELL, ARTEX_EXEC_UID and ARTEX_EXEC_GID.
// auto, the default, turns the shell on only where the server runs as root
// on Linux, since only there can each command drop to the executor
// identity. on turns it on anyway, without the drop when not root, and
// returns a warning saying so.
func ResolveShell(getenv func(string) string, euid int) (ShellConfig, string, error) {
	cfg := ShellConfig{UID: DefaultExecID, GID: DefaultExecID}
	for _, v := range []struct {
		name string
		dst  *int
	}{{"ARTEX_EXEC_UID", &cfg.UID}, {"ARTEX_EXEC_GID", &cfg.GID}} {
		s := strings.TrimSpace(getenv(v.name))
		if s == "" {
			continue
		}
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 || n > 1<<31-1 {
			return ShellConfig{}, "", fmt.Errorf("%s=%q is not an unprivileged id (a number above 0)", v.name, s)
		}
		*v.dst = n
	}
	canDrop := runtime.GOOS == "linux" && euid == 0
	switch mode := strings.ToLower(strings.TrimSpace(getenv("ARTEX_CHAT_SHELL"))); mode {
	case "", ShellAuto:
		cfg.Enabled, cfg.Drop = canDrop, canDrop
	case ShellOn:
		cfg.Enabled, cfg.Drop = true, canDrop
		if !canDrop {
			return cfg, "ARTEX_CHAT_SHELL=on without root on Linux: chat agents' Bash commands run as the server's own user and can read the data directory, including every conversation's identity token", nil
		}
	case ShellOff:
	default:
		return ShellConfig{}, "", fmt.Errorf("ARTEX_CHAT_SHELL=%q must be auto, on or off", mode)
	}
	return cfg, "", nil
}

const (
	scopeTokenFile  = "runner-scope-token"
	shellScriptFile = "shell-prefix.sh"
	shellEnvFile    = "shell-env"
	proxyCAFile     = "runner-proxy-ca.pem"
	proxyCABundle   = "runner-proxy-ca-bundle.pem"
	scopeTokenHdr   = "X-Artex-Runner-Token"
	maxScopeTargets = 64
)

// SetShell turns on the Bash tool for the runner's conversations. It writes
// the scope hook's token, which only answers scope questions and so may be
// readable by the executor, and with Drop the wrapper Claude Code runs every
// Bash command and hook through.
func (r *Runner) SetShell(cfg ShellConfig) error {
	if !cfg.Enabled {
		r.shell = ShellConfig{}
		return nil
	}
	if r.hookURL == "" {
		return errors.New("the chat shell needs the runner hook: call SetHooks first")
	}
	if cfg.Drop {
		if err := r.prepareDrop(cfg, r.scopeTokenPath); err != nil {
			return err
		}
	}
	if err := r.writeShellScript(cfg); err != nil {
		return err
	}
	r.shell = cfg
	return nil
}

// writeShellScript writes the wrapper Claude Code runs every Bash command
// and hook through: artex-cc exec-shell, which keeps only an allowlisted
// environment, adds the runner's shell env file, and drops privileges when
// cfg.Drop.
func (r *Runner) writeShellScript(cfg ShellConfig) error {
	dir := filepath.Join(r.dataDir, "chat-mcp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	drop := ""
	if cfg.Drop {
		drop = fmt.Sprintf("--drop %d %d ", cfg.UID, cfg.GID)
	}
	r.shellEnvPath = filepath.Join(dir, shellEnvFile)
	script := fmt.Sprintf("#!/bin/sh\nexec %s exec-shell %s--env %s \"$1\"\n", shellQuote(r.shellExe), drop, shellQuote(r.shellEnvPath))
	r.shellScript = filepath.Join(dir, shellScriptFile)
	return os.WriteFile(r.shellScript, []byte(script), 0o700) //nolint:gosec // the server's user runs it as Claude Code's shell prefix
}

// SetProxy routes the chat shell's traffic through the recording proxy at
// proxyURL: Bash commands get the proxy variables and trust the proxy's CA,
// caCert, on top of the system's, so HTTPS through it verifies. Only the
// commands get them, through the shell env file, not claude itself, whose
// own API traffic must not pass the MITM proxy. Without the shell it does
// nothing.
func (r *Runner) SetProxy(proxyURL, caCert string) error {
	if !r.shell.Enabled || proxyURL == "" {
		return nil
	}
	ca, err := os.ReadFile(caCert) //nolint:gosec // the recording proxy's own CA certificate
	if err != nil {
		return fmt.Errorf("read the proxy CA: %w", err)
	}
	caPath := filepath.Join(r.dataDir, proxyCAFile)
	if err := os.WriteFile(caPath, ca, 0o644); err != nil { //nolint:gosec // a CA certificate is public; the shell must read it
		return err
	}
	bundle := append([]byte(nil), ca...)
	for _, sys := range []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/cert.pem"} {
		if b, err := os.ReadFile(sys); err == nil { //nolint:gosec // fixed system paths
			bundle = append(append(bundle, '\n'), b...)
			break
		}
	}
	bundlePath := filepath.Join(r.dataDir, proxyCABundle)
	if err := os.WriteFile(bundlePath, bundle, 0o644); err != nil { //nolint:gosec // public certificates
		return err
	}
	var env []string
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"} {
		env = append(env, name+"="+proxyURL)
	}
	env = append(env, "NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1", "NODE_USE_ENV_PROXY=1")
	for _, name := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO"} {
		env = append(env, name+"="+bundlePath)
	}
	env = append(env, "NODE_EXTRA_CA_CERTS="+caPath)
	return os.WriteFile(r.shellEnvPath, []byte(strings.Join(env, "\n")+"\n"), 0o600)
}

// SetHooks gives every conversation a PreToolUse hook on all tools that asks
// url, the server's /runner/pretooluse endpoint, whether a call may run. It
// writes the token the hook sends, which only gets such answers, so it may
// be readable by the executor.
func (r *Runner) SetHooks(url string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the artex-cc binary: %w", err)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	token := hex.EncodeToString(buf)
	tokenPath := filepath.Join(r.dataDir, scopeTokenFile)
	if err := os.WriteFile(tokenPath, []byte(token), 0o600); err != nil {
		return err
	}
	r.shellExe, r.scopeToken, r.scopeTokenPath, r.hookURL = exe, token, tokenPath, url
	return nil
}

func (r *Runner) prepareDrop(cfg ShellConfig, tokenPath string) error {
	if err := os.Chown(tokenPath, 0, cfg.GID); err != nil {
		return err
	}
	if err := os.Chmod(tokenPath, 0o640); err != nil { //nolint:gosec // the token only answers scope questions
		return err
	}
	// The executor needs to reach its own workspace below chat-workspaces,
	// not list the others.
	ws := filepath.Join(r.dataDir, chatWorkspacesDir)
	if err := os.MkdirAll(ws, 0o711); err != nil { //nolint:gosec // traverse only
		return err
	}
	return os.Chmod(ws, 0o711) //nolint:gosec // traverse only
}

// ScopeToken is the token the runner hook sends, empty without hooks.
func (r *Runner) ScopeToken() string {
	return r.scopeToken
}

// shellArgs and shellEnv are what Start adds for the Bash tool.
func (r *Runner) shellArgs() []string {
	if !r.shell.Enabled {
		return nil
	}
	return []string{"Bash"}
}

func (r *Runner) shellEnv() []string {
	if !r.shell.Enabled {
		return nil
	}
	return []string{"CLAUDE_CODE_SHELL_PREFIX=" + r.shellScript}
}

// hookTimeout bounds a hook call, which waits for an approval when a rule
// asks for one.
const hookTimeout = time.Hour

// shellHooks is the settings' hooks block: a PreToolUse hook on every tool
// that the server answers; see RunnerHookHandler.
func (r *Runner) shellHooks(id string) map[string]any {
	if r.hookURL == "" {
		return nil
	}
	cmd := strings.Join([]string{
		shellQuote(r.shellExe), "hook", "pre-tool-use",
		"--url", shellQuote(r.hookURL),
		"--token-file", shellQuote(r.scopeTokenPath),
		"--conversation", shellQuote(id),
	}, " ")
	return map[string]any{
		"PreToolUse": []any{map[string]any{
			"matcher": "*",
			"hooks":   []any{map[string]any{"type": "command", "command": cmd, "timeout": int(hookTimeout / time.Second)}},
		}},
	}
}

const (
	gateBeforeUsage = "Blocked: ARTEX checks this session's usage limits before it runs shell commands or ARTEX tools that change state, and claude reports them only after the session's first tool result. Run the call again."
	gateHeld        = "Blocked: this session started over a wrap-up threshold and is paused until the operator chooses whether to proceed."
	// usageGrace is how long the gate waits, after the first tool result,
	// for the usage reading claude sends right after it, if it sends one.
	usageGrace = 2 * time.Second
)

// usageGate is why a conversation may not run a shell command or a
// state-changing ARTEX tool yet, or empty. Before its process reports a
// tool result, claude has sent no usage reading, so a call could act in a
// session the runner would hold; one that is being held may not act at
// all. Without readings, as with an API key, only the first call waits for
// a tool result.
func (r *Runner) usageGate(ctx context.Context, id string) string {
	w := r.wrapup
	if w == nil || !tools.WrapupAutomatic {
		return ""
	}
	r.mu.Lock()
	rc := r.processes[id]
	r.mu.Unlock()
	if rc == nil {
		return ""
	}
	if !rc.readUsage.Load() {
		if !rc.toolResulted.Load() {
			return gateBeforeUsage
		}
		t := time.NewTimer(usageGrace)
		defer t.Stop()
		for !rc.readUsage.Load() {
			select {
			case <-ctx.Done():
				return gateBeforeUsage
			case <-t.C:
				// No reading came, so this session reports none; stop waiting.
				rc.readUsage.Store(true)
				return ""
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holding[id] {
		return gateHeld
	}
	return ""
}

// chownWorkspace hands a conversation's workspace to the executor, so its
// Bash commands can work there.
func (r *Runner) chownWorkspace(dir string) error {
	if !r.shell.Drop {
		return nil
	}
	return os.Chown(dir, r.shell.UID, r.shell.GID) //nolint:gosec // dir is the workspace of a UUID-validated conversation id
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var (
	urlTarget      = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s'"<>|;&()]+`)
	ipv4Target     = regexp.MustCompile(`(?:^|[^\w.])(\d{1,3}(?:\.\d{1,3}){3})(?:/(\d{1,2})|-(\d{1,3}))?`)
	hostPortTarget = regexp.MustCompile(`(?i)(?:^|[^\w.@/-])((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]):(\d{1,5})\b`)
)

// CommandTargets lists the network targets a shell command names: the host
// of each URL, IPv4 addresses, both ends of IPv4 CIDRs and of last-octet
// ranges (10.0.0.1-50), and the host of host:port. A bare host name is not
// read as a target, since a file name such as x.py is a valid one. This
// sees only what the command declares; a program can still connect to a
// host it was not given.
func CommandTargets(cmd string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(t string) {
		t = strings.ToLower(strings.TrimSuffix(t, "."))
		if t == "" || seen[t] {
			return
		}
		if a, err := netip.ParseAddr(t); err == nil && a.IsUnspecified() {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, m := range urlTarget.FindAllString(cmd, -1) {
		if u, err := url.Parse(m); err == nil {
			add(u.Hostname())
		}
	}
	for _, loc := range ipv4Target.FindAllStringSubmatchIndex(cmd, -1) {
		if end := loc[1]; end < len(cmd) && (cmd[end] == '.' || cmd[end] == '_' || isAlnum(cmd[end])) {
			continue
		}
		m := make([]string, 4)
		for i := range m {
			if loc[2*i] >= 0 {
				m[i] = cmd[loc[2*i]:loc[2*i+1]]
			}
		}
		a, err := netip.ParseAddr(m[1])
		if err != nil {
			continue
		}
		switch {
		case m[2] != "":
			bits, _ := strconv.Atoi(m[2])
			p, err := a.Prefix(bits)
			if err != nil {
				add(a.String())
				continue
			}
			add(p.Addr().String())
			add(lastAddr(p).String())
		case m[3] != "":
			add(a.String())
			last, err := strconv.Atoi(m[3])
			if err == nil && last <= 255 {
				b := a.As4()
				b[3] = byte(last)
				add(netip.AddrFrom4(b).String())
			}
		default:
			add(a.String())
		}
	}
	for _, m := range hostPortTarget.FindAllStringSubmatch(cmd, -1) {
		if port, err := strconv.Atoi(m[2]); err == nil && port > 0 && port <= 65535 {
			add(m[1])
		}
	}
	return out
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	host := 32 - p.Bits()
	for i := 3; i >= 0 && host > 0; i-- {
		n := min(host, 8)
		b[i] |= byte(1<<n - 1)
		host -= n
	}
	return netip.AddrFrom4(b)
}

// SetUserConfig makes conversations load the user-level Claude Code
// configuration (settings, plugins, skills, CLAUDE.md) of the account the
// server runs as. Off, they load only the runner's own --settings.
func (r *Runner) SetUserConfig(on bool) {
	r.userConfig = on
}

// configArgs keeps every settings source but the runner's own --settings
// out of a conversation. Project and local settings are never loaded: they
// come from the workspace, which the conversation's shell can write, so a
// planted .claude/settings.json could add hooks or env, such as a shell
// prefix that undoes the privilege drop. Without user config, skills and
// commands are off too, since they come from the user's plugins.
func (r *Runner) configArgs() []string {
	if r.userConfig {
		return []string{"--setting-sources", "user"}
	}
	return []string{"--setting-sources", "", "--disable-slash-commands"}
}

func (r *Runner) configEnv() []string {
	if r.userConfig {
		return nil
	}
	return []string{"CLAUDE_CODE_DISABLE_CLAUDE_MDS=1"}
}
