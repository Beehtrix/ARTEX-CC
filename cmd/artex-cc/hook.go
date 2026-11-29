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

// cmdHook runs the runner's Claude Code hooks. pre-tool-use passes a
// PreToolUse event to the server and blocks the call, with exit code 2, when
// the server denies it or cannot be asked.
func cmdHook(args []string) {
	if len(args) == 0 || args[0] != "pre-tool-use" {
		fmt.Fprintln(os.Stderr, "usage: artex-cc hook pre-tool-use --url URL --token-file FILE --conversation ID")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("hook pre-tool-use", flag.ExitOnError)
	hookURL := fs.String("url", "", "the server's /runner/pretooluse endpoint")
	tokenFile := fs.String("token-file", "", "file holding the runner hook token")
	conversation := fs.String("conversation", "", "the conversation whose call this is")
	fs.Parse(args[1:])
	os.Exit(runPreToolUseHook(os.Stdin, os.Stderr, *hookURL, *tokenFile, *conversation))
}

func runPreToolUseHook(stdin io.Reader, stderr io.Writer, hookURL, tokenFile, conversation string) int {
	var ev struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if err := json.NewDecoder(io.LimitReader(stdin, 4<<20)).Decode(&ev); err != nil || ev.ToolName == "" {
		fmt.Fprintln(stderr, "Blocked: the ARTEX hook could not read this tool call.")
		return 2
	}
	decision, reason, err := askHook(hookURL, tokenFile, conversation, ev.ToolName, ev.ToolInput)
	if err != nil {
		fmt.Fprintf(stderr, "Blocked: ARTEX could not check this %s call (%v). Try again shortly.\n", ev.ToolName, err)
		return 2
	}
	if decision != "allow" {
		fmt.Fprintln(stderr, reason)
		return 2
	}
	return 0
}

func askHook(hookURL, tokenFile, conversation, tool string, input json.RawMessage) (string, string, error) {
	token, err := os.ReadFile(tokenFile) //nolint:gosec // the runner names its own token file
	if err != nil {
		return "", "", err
	}
	body, _ := json.Marshal(map[string]any{"conversation": conversation, "tool_name": tool, "tool_input": input})
	req, err := http.NewRequest(http.MethodPost, hookURL, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Artex-Runner-Token", strings.TrimSpace(string(token)))
	resp, err := (&http.Client{Timeout: time.Hour}).Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("status %s", resp.Status)
	}
	var out struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", "", err
	}
	return out.Decision, out.Reason, nil
}
