package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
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
	// ScopeURL is the server's /runner/scope endpoint the scope hook calls.
	ScopeURL string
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
	execDropScript  = "exec-drop.sh"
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
	r.shellExe, r.scopeToken, r.scopeTokenPath = exe, token, tokenPath
	if cfg.Drop {
		if err := r.prepareDrop(cfg, exe, tokenPath); err != nil {
			return err
		}
	}
	r.shell = cfg
	return nil
}

func (r *Runner) prepareDrop(cfg ShellConfig, exe, tokenPath string) error {
	if err := os.Chown(tokenPath, 0, cfg.GID); err != nil {
		return err
	}
	if err := os.Chmod(tokenPath, 0o640); err != nil { //nolint:gosec // the token only answers scope questions
		return err
	}
	dir := filepath.Join(r.dataDir, "chat-mcp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	script := fmt.Sprintf("#!/bin/sh\nexec %s exec-drop %d %d \"$1\"\n", shellQuote(exe), cfg.UID, cfg.GID)
	r.dropScript = filepath.Join(dir, execDropScript)
	if err := os.WriteFile(r.dropScript, []byte(script), 0o700); err != nil { //nolint:gosec // root runs it as Claude Code's shell prefix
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

// ScopeToken is the token the scope hook sends, empty with the shell off.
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
	if !r.shell.Drop {
		return nil
	}
	return []string{"CLAUDE_CODE_SHELL_PREFIX=" + r.dropScript}
}

// shellHooks is the settings' hooks block: a PreToolUse hook on Bash that
// refuses commands naming a target outside the engagement scope.
func (r *Runner) shellHooks(id string) map[string]any {
	if !r.shell.Enabled {
		return nil
	}
	cmd := strings.Join([]string{
		shellQuote(r.shellExe), "hook", "bash-scope",
		"--url", shellQuote(r.shell.ScopeURL),
		"--token-file", shellQuote(r.scopeTokenPath),
		"--conversation", shellQuote(id),
	}, " ")
	return map[string]any{
		"PreToolUse": []any{map[string]any{
			"matcher": "Bash",
			"hooks":   []any{map[string]any{"type": "command", "command": cmd, "timeout": 30}},
		}},
	}
}

const (
	shellBeforeUsage = "Blocked: ARTEX checks this session's usage limits before it runs shell commands, and claude reports them only after the session's first tool result. Run the command again."
	shellHeld        = "Blocked: this session started over a wrap-up threshold and is paused until the operator chooses whether to proceed."
	// usageGrace is how long the gate waits, after the first tool result,
	// for the usage reading claude sends right after it, if it sends one.
	usageGrace = 2 * time.Second
)

// shellGate is why a conversation may not run a shell command yet, or
// empty. Before its process reports a tool result, claude has sent no usage
// reading, so a command could run in a session the runner would hold; one
// that is being held may not run anything. Without readings, as with an API
// key, only the first command waits for a tool result.
func (r *Runner) shellGate(ctx context.Context, id string) string {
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
			return shellBeforeUsage
		}
		t := time.NewTimer(usageGrace)
		defer t.Stop()
		for !rc.readUsage.Load() {
			select {
			case <-ctx.Done():
				return shellBeforeUsage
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
		return shellHeld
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

// ScopeDenial is a target the scope hook refuses, with the reason.
type ScopeDenial struct {
	Target string `json:"target"`
	Reason string `json:"reason"`
}

// RunnerScopeHandler answers the scope hook: POST {"targets": [...]} with
// the runner token returns {"denied": [...]}, the targets outside the
// engagement scope. Pending scope entries do not count until approved.
func (a *API) RunnerScopeHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runner, ok := a.runner.(*Runner)
		if !ok || runner.ScopeToken() == "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(scopeTokenHdr)), []byte(runner.ScopeToken())) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var body struct {
			Conversation string   `json:"conversation"`
			Targets      []string `json:"targets"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid body")
			return
		}
		if len(body.Targets) > maxScopeTargets {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("at most %d targets", maxScopeTargets))
			return
		}
		if body.Conversation != "" {
			if msg := runner.shellGate(r.Context(), body.Conversation); msg != "" {
				writeJSON(w, http.StatusOK, map[string]any{"blocked": msg, "denied": []ScopeDenial{}})
				return
			}
		}
		denied := []ScopeDenial{}
		for _, t := range body.Targets {
			ok, reason, _, err := a.store.IsInScope(r.Context(), a.taskID, t)
			if err != nil {
				slog.Error("runner scope check", "err", err)
				writeError(w, http.StatusInternalServerError, "scope check failed")
				return
			}
			if !ok {
				denied = append(denied, ScopeDenial{Target: t, Reason: reason})
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"denied": denied})
	})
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
