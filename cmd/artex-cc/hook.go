package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/api"
)

// secretEnvPrefixes name the variables exec-drop keeps from Bash commands:
// ARTEX's own (database DSN, credential key, tokens) and the model
// providers' credentials claude itself needs.
var secretEnvPrefixes = []string{"ARTEX_", "ANTHROPIC_", "CLAUDE_CODE_OAUTH", "AWS_", "AZURE_", "GOOGLE_APPLICATION_CREDENTIALS", "VAULT_"}

func dropEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		keep := true
		for _, p := range secretEnvPrefixes {
			if strings.HasPrefix(kv, p) {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, kv)
		}
	}
	return out
}

// cmdHook runs the runner's Claude Code hooks. bash-scope reads a PreToolUse
// event on stdin and blocks, with exit code 2, a Bash command that names a
// target outside the engagement scope, or any command naming a target when
// the scope cannot be checked.
func cmdHook(args []string) {
	if len(args) == 0 || args[0] != "bash-scope" {
		fmt.Fprintln(os.Stderr, "usage: artex-cc hook bash-scope --url URL --token-file FILE")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("hook bash-scope", flag.ExitOnError)
	scopeURL := fs.String("url", "", "the server's /runner/scope endpoint")
	tokenFile := fs.String("token-file", "", "file holding the runner scope token")
	conversation := fs.String("conversation", "", "the conversation whose command this is")
	fs.Parse(args[1:])
	os.Exit(runBashScopeHook(os.Stdin, os.Stderr, *scopeURL, *tokenFile, *conversation))
}

func runBashScopeHook(stdin io.Reader, stderr io.Writer, scopeURL, tokenFile, conversation string) int {
	var ev struct {
		ToolName  string `json:"tool_name"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(io.LimitReader(stdin, 4<<20)).Decode(&ev); err != nil {
		fmt.Fprintln(stderr, "ARTEX scope gate: unreadable hook input:", err)
		return 2
	}
	if ev.ToolName != "Bash" {
		return 0
	}
	targets := api.CommandTargets(ev.ToolInput.Command)
	if len(targets) == 0 && conversation == "" {
		return 0
	}
	blocked, denied, err := checkScope(scopeURL, tokenFile, conversation, targets)
	if err != nil {
		fmt.Fprintf(stderr, "Blocked: the ARTEX scope gate could not check this command (%v). Try again shortly.\n", err)
		return 2
	}
	if blocked != "" {
		fmt.Fprintln(stderr, blocked)
		return 2
	}
	if len(denied) == 0 {
		return 0
	}
	parts := make([]string, len(denied))
	for i, d := range denied {
		parts[i] = fmt.Sprintf("%s (%s)", d.Target, d.Reason)
	}
	fmt.Fprintf(stderr, "Blocked by the ARTEX scope gate: %s. Only targets in the approved engagement scope may be named; ask the operator to approve them on the Scope tab, or add them with add_task_scope and wait for approval.\n", strings.Join(parts, "; "))
	return 2
}

func checkScope(scopeURL, tokenFile, conversation string, targets []string) (string, []api.ScopeDenial, error) {
	token, err := os.ReadFile(tokenFile) //nolint:gosec // the runner names its own token file
	if err != nil {
		return "", nil, err
	}
	if targets == nil {
		targets = []string{}
	}
	body, _ := json.Marshal(map[string]any{"conversation": conversation, "targets": targets})
	req, err := http.NewRequest(http.MethodPost, scopeURL, bytes.NewReader(body))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Artex-Runner-Token", strings.TrimSpace(string(token)))
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("status %s", resp.Status)
	}
	var out struct {
		Blocked string            `json:"blocked"`
		Denied  []api.ScopeDenial `json:"denied"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", nil, err
	}
	return out.Blocked, out.Denied, nil
}
