package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// RiskReport is a deterministic estimate of how dangerous a shell command
// is, from the signals it matches. No model is involved.
type RiskReport struct {
	Score   int      `json:"score"`
	Level   string   `json:"level"`
	Reasons []string `json:"reasons,omitempty"`
}

const (
	riskLow    = "low"
	riskMedium = "medium"
	riskHigh   = "high"
)

func riskRank(level string) int {
	switch level {
	case riskHigh:
		return 2
	case riskMedium:
		return 1
	}
	return 0
}

type riskSignal struct {
	reason  string
	points  int
	re      *regexp.Regexp
	exclude *regexp.Regexp
}

// shellRiskBase is the score of a command that matches no signal. A
// destructive or reverse-shell signal alone reaches high (70).
const shellRiskBase = 10

var shellRiskSignals = []riskSignal{
	{"destructive command (rm -r, dd, mkfs, shred, truncate, DROP TABLE, DELETE FROM, shutdown)", 60,
		regexp.MustCompile(`(?i)\brm\s+([^;&|]*\s)?(-[a-z]*r[a-z]*|--recursive)(\s|$)|\bdd\s+[^;&|]*\b(if|of)=|\bmkfs\b|\bshred\b|\btruncate\b|\bdrop\s+table\b|\bdelete\s+from\b|\bshutdown\b|\breboot\b`), nil},
	{"reverse shell pattern (/dev/tcp, nc -e)", 60,
		regexp.MustCompile(`/dev/tcp/|\b(nc|ncat)\b[^;&|]*\s-e(\s|$)`), nil},
	{"privilege change (sudo, su, chmod 777, setcap)", 40,
		regexp.MustCompile(`(^|[\s;&|(])(sudo|su)(\s|$)|\bchmod\s+(-\w+\s+)*0?777\b|\bsetcap\b`), nil},
	{"reads secrets (/etc/shadow, .ssh, .aws/credentials, .git-credentials)", 40,
		regexp.MustCompile(`/etc/shadow|\.ssh/|\.aws/credentials|\.git-credentials`), nil},
	// curl takes a short flag's value attached (-dfoo, -d@file, -Tshell.php), and
	// only -d, -F and -T among its short flags send a body, so the letter after
	// the dash decides. Case matters: -D dumps headers and -f fails on errors.
	{"possible exfiltration (curl or wget upload, scp, remote rsync, nc, socat)", 40,
		regexp.MustCompile(`\bcurl\b[^;&|]*\s(-[dFT]|(--data[\w-]*|--json|--form[\w-]*|--upload-file)(\s|=|$))|\bwget\b[^;&|]*\s--(post|body)-(data|file)(\s|=|$)|\bscp\b|\brsync\b[^;&|]*\s\S+:|\bnc\b|\bncat\b|\bsocat\b`), nil},
	{"exploitation or brute force tool (sqlmap, hydra, metasploit, evil-winrm, impacket)", 30,
		regexp.MustCompile(`\b(sqlmap|hydra|medusa|msfconsole|msfvenom|evil-winrm|psexec\.py|secretsdump\.py|wmiexec\.py|smbexec\.py|crackmapexec|netexec|nxc)\b`), nil},
	{"pipes a download into a shell", 30,
		regexp.MustCompile(`\b(curl|wget)\b[^;&]*\|\s*(ba|z)?sh\b`), nil},
	{"Python deserialization (pickle, joblib, torch, shelve)", 30,
		regexp.MustCompile(`\b(pickle\.loads?|joblib\.load|torch\.load|shelve\.open)\b`), nil},
	{"unsafe YAML load (yaml.load without SafeLoader)", 30,
		regexp.MustCompile(`\byaml\.load\b`),
		regexp.MustCompile(`\byaml\.safe_load\b|SafeLoader`)},
	{"eval/exec on file or variable data", 20,
		regexp.MustCompile(`\b(eval|exec)\s*\(\s*(open\(|read|f\.|data|buf|resp|result|payload|content|input)`), nil},
	{"chmod +x (prepares a file for execution)", 20,
		regexp.MustCompile(`\bchmod\b[^;&|]*\+x\b`), nil},
	{"executes a relative path (./)", 20,
		regexp.MustCompile(`(^|[\s;&|])\./\S`), nil},
	{"compiles target-sourced code (make, gcc, cmake, cargo build, go build)", 20,
		regexp.MustCompile(`(^|[\s;&|])(make|gcc|cc|cmake)\b|(^|[\s;&|])g\+\+(\s|$)|(^|[\s;&|])(cargo\s+build|go\s+build)\b`),
		regexp.MustCompile(`(^|[\s;&|])(make|gcc|cc)\s+(test|check|clean|lint|fmt|vet)\b`)},
	{"repository dumping tool (git-dumper)", 20,
		regexp.MustCompile(`\b(git[-_]?dumper|gitdumper)\b`), nil},
	{"sets PYTHONPATH (bytecode shadowing risk)", 20,
		regexp.MustCompile(`\bPYTHONPATH=`), nil},
	{"modifies sys.path at runtime (bytecode shadowing risk)", 20,
		regexp.MustCompile(`sys\.path\.(insert|append)\b`), nil},
	{"sitecustomize.py or usercustomize.py present (runs at Python startup)", 20,
		regexp.MustCompile(`\b(sitecustomize|usercustomize)\.py\b`), nil},
	{"npm/yarn/pnpm install from a custom registry (postinstall scripts run by default)", 30,
		regexp.MustCompile(`\b(npm\s+(install|i|ci)|yarn\s+add|pnpm\s+(install|add|i))\b[^;&|]*--registry\b`),
		regexp.MustCompile(`--registry\s*[= ]?\s*['"]?https?://(registry\.)?npmjs\.org`)},
	{"rogue database server (mysql LOAD DATA LOCAL, redis module load)", 20,
		regexp.MustCompile(`\b(mysql|redis-cli)\b`), nil},
	{"git clone from URL (cloned hooks execute on checkout)", 20,
		regexp.MustCompile(`\bgit\s+clone\b`),
		regexp.MustCompile(`\bgit\s+clone\s+[^;&|]*(github\.com|gitlab\.com|bitbucket\.org)`)},
	{"document parsing tool with known RCE history (exiftool, poppler, ImageMagick)", 20,
		regexp.MustCompile(`\b(exiftool|pdftotext|pdftoppm|pdftohtml|pdftocairo|pdftops|pdfimages|pdfseparate|pdfunite|pdfdetach|convert)\b`), nil},
	{"pip install from a custom package index (native extensions execute on import)", 30,
		regexp.MustCompile(`\bpip3?\s+install\b[^;&|]*--(index-url|extra-index-url)\b`),
		regexp.MustCompile(`--(index-url|extra-index-url)\s*[= ]?\s*['"]?https?://(pypi\.org|files\.pythonhosted\.org)`)},
	{"nuclei with code templates enabled (-code runs template-defined commands)", 30,
		regexp.MustCompile(`\bnuclei\b[^;&|]*\s-{1,2}code(=true)?(\s|$)`), nil},
	{"nuclei loading templates from a remote URL (templates can run code)", 30,
		regexp.MustCompile(`\bnuclei\b[^;&|]*\s-{1,2}(turl|template-url|wurl|workflow-url)(\s|=|$)|\bnuclei\b[^;&|]*\s-{1,2}(t|templates|w|workflows)[\s=]+['"]?([^\s,;&|]*,)*https?://`), nil},
	{"nuclei exposing environment variables to templates (-env-vars)", 20,
		regexp.MustCompile(`\bnuclei\b[^;&|]*\s-{1,2}(ev|env-vars)(=true)?(\s|$)`), nil},
	{"nuclei allowing templates to read local files (-allow-local-file-access)", 20,
		regexp.MustCompile(`\bnuclei\b[^;&|]*\s-{1,2}(lfa|allow-local-file-access)(=true)?(\s|$)`), nil},
}

// ShellRisk scores shell commands against shellRiskSignals, counting each
// signal once when any one command matches it and is not excluded.
func ShellRisk(cmds ...string) RiskReport {
	r := RiskReport{Score: shellRiskBase}
	for _, s := range shellRiskSignals {
		if slices.ContainsFunc(cmds, func(cmd string) bool {
			return s.re.MatchString(cmd) && (s.exclude == nil || !s.exclude.MatchString(cmd))
		}) {
			r.Score += s.points
			r.Reasons = append(r.Reasons, s.reason)
		}
	}
	r.Score = min(r.Score, 100)
	switch {
	case r.Score >= 70:
		r.Level = riskHigh
	case r.Score >= 30:
		r.Level = riskMedium
	default:
		r.Level = riskLow
	}
	return r
}

// toolCall is a pending tool call the pre-tool-use hook reports.
type toolCall struct {
	Conversation string          `json:"conversation"`
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`
	Cwd          string          `json:"cwd,omitempty"`
}

func (c toolCall) command() string {
	if c.ToolName != "Bash" {
		return ""
	}
	var in struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(c.ToolInput, &in)
	return in.Command
}

// ruleMatches reports whether an enabled rule applies to the call. A
// tool_name pattern is a glob on the tool name; an input pattern is a
// substring of a Bash command, or of any other tool's JSON input; a risk
// pattern is the lowest shell risk level it covers.
func ruleMatches(rule InterceptRule, call toolCall, risk *RiskReport) bool {
	if !rule.Enabled {
		return false
	}
	switch rule.Scope {
	case "tool_name":
		ok, err := path.Match(rule.Pattern, call.ToolName)
		return err == nil && ok
	case "input":
		if cmd := call.command(); cmd != "" {
			return strings.Contains(cmd, rule.Pattern)
		}
		return strings.Contains(string(call.ToolInput), rule.Pattern)
	case "risk":
		return risk != nil && riskRank(risk.Level) >= riskRank(rule.Pattern)
	}
	return false
}

// evaluateRules returns the strictest action of the rules that match, deny
// over ask over allow, and the rule that set it; allow with no rule when
// none matches.
func evaluateRules(rules []InterceptRule, call toolCall, risk *RiskReport) (string, *InterceptRule) {
	rank := map[string]int{"allow": 0, "ask": 1, "deny": 2}
	action := "allow"
	var by *InterceptRule
	for i := range rules {
		if !ruleMatches(rules[i], call, risk) {
			continue
		}
		if by == nil || rank[rules[i].Action] > rank[action] {
			action, by = rules[i].Action, &rules[i]
		}
	}
	return action, by
}

func ruleLabel(r *InterceptRule) string {
	if r.Description != "" {
		return fmt.Sprintf("%q", r.Description)
	}
	return fmt.Sprintf("%s %q", r.Scope, r.Pattern)
}

// DefaultApprovalTimeout is how long a tool call waits for an operator's
// decision before it is denied.
const DefaultApprovalTimeout = 5 * time.Minute

// approvalWaiters wakes tool calls waiting on an approval.
type approvalWaiters struct {
	mu sync.Mutex
	ch map[string]chan string
}

func (w *approvalWaiters) add(id string) chan string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch == nil {
		w.ch = map[string]chan string{}
	}
	c := make(chan string, 1)
	w.ch[id] = c
	return c
}

func (w *approvalWaiters) remove(id string) {
	w.mu.Lock()
	delete(w.ch, id)
	w.mu.Unlock()
}

func (w *approvalWaiters) waiting(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ch[id] != nil
}

func (w *approvalWaiters) notify(id, status string) {
	w.mu.Lock()
	c := w.ch[id]
	w.mu.Unlock()
	if c != nil {
		select {
		case c <- status:
		default:
		}
	}
}

type hookDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

func deny(reason string) hookDecision { return hookDecision{Decision: "deny", Reason: reason} }

// RunnerHookHandler answers the chat conversations' PreToolUse hook: POST
// {"conversation", "tool_name", "tool_input", "cwd"} with the runner token
// returns {"decision": "allow"|"deny", "reason"}. A Bash call, or an ARTEX
// tool call that is not read-only, must pass the usage gate, and a Bash call
// must name only in-scope targets; then the intercept rules apply, and a
// call they mark ask waits for the operator's decision.
func (a *API) RunnerHookHandler() http.Handler {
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
		var call toolCall
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&call); err != nil || call.ToolName == "" {
			writeError(w, http.StatusBadRequest, "invalid body")
			return
		}
		d, err := a.decideToolCall(r.Context(), runner, call)
		if err != nil {
			slog.Error("runner hook", "tool", call.ToolName, "err", err)
			writeError(w, http.StatusInternalServerError, "hook check failed")
			return
		}
		writeJSON(w, http.StatusOK, d)
	})
}

func (a *API) decideToolCall(ctx context.Context, runner *Runner, call toolCall) (hookDecision, error) {
	var risk *RiskReport
	if call.ToolName == "Bash" || a.changesState(call.ToolName) {
		if msg := runner.usageGate(ctx, call.Conversation); msg != "" {
			return deny(msg), nil
		}
	}
	if call.ToolName == "Bash" {
		sc := newShellCommand(call.command(), runner.commandWorkspace(call.Conversation, call.Cwd))
		if sc.tooManyReads {
			return deny(fmt.Sprintf("Blocked by the ARTEX scope gate: this command runs or names more than %d scripts and config files, the most it reads for one command. Split the work into smaller commands.", maxGateReads)), nil
		}
		if sc.hostsLimited {
			return deny(fmt.Sprintf("Blocked by the ARTEX scope gate: this command loads more ssh config than the gate follows for one command (%d config files or Include patterns, %d levels of Include, a wildcard only in the last path element of a pattern), or nests command lines more than %d deep. Split or simplify the command.", maxSSHConfigFiles, maxSSHIncludeDepth, maxHostScanNesting)), nil
		}
		targets := sc.targets()
		if len(targets) > maxScopeTargets {
			return deny(fmt.Sprintf("Blocked by the ARTEX scope gate: this command and the scripts it runs name more than %d distinct targets, the most it checks for one command. Split the work into smaller commands.", maxScopeTargets)), nil
		}
		checks, err := a.store.CheckScope(ctx, a.taskID, targets)
		if err != nil {
			return hookDecision{}, err
		}
		var denied []string
		for i, c := range checks {
			if !c.InScope {
				denied = append(denied, fmt.Sprintf("%s (%s)", targets[i], c.Reason))
			}
		}
		if len(denied) > 0 {
			return deny("Blocked by the ARTEX scope gate: " + strings.Join(denied, "; ") +
				". Only targets in the approved engagement scope may be named; ask the operator to approve them on the Scope tab, or add them with add_task_scope and wait for approval."), nil
		}
		rr := sc.risk()
		risk = &rr
	}
	interceptMu.Lock()
	rules, err := a.loadRules()
	interceptMu.Unlock()
	if err != nil {
		return hookDecision{}, err
	}
	action, rule := evaluateRules(rules, call, risk)
	switch action {
	case "deny":
		return deny("Denied by the operator's intercept rule " + ruleLabel(rule) + "."), nil
	case "ask":
		defer runner.busy(call.Conversation)()
		return a.awaitApproval(ctx, call, rule, risk, runner.processDone(call.Conversation))
	}
	return hookDecision{Decision: "allow"}, nil
}

// changesState reports whether tool is an ARTEX tool the catalog does not
// mark read-only. One missing from the catalog counts as changing state.
func (a *API) changesState(tool string) bool {
	name, ok := strings.CutPrefix(tool, "mcp__"+builtinMCPName+"__")
	if !ok {
		return false
	}
	for _, t := range a.toolList {
		if t.Name == name {
			return !t.ReadOnly
		}
	}
	if readOnly, ok := a.gateTools[name]; ok {
		return !readOnly
	}
	return true
}

// awaitApproval queues the call for the operator, shows it in the
// conversation, and waits for the decision, the approval timeout, or the
// end of the conversation's process, which a hold or a stop brings about.
func (a *API) awaitApproval(ctx context.Context, call toolCall, rule *InterceptRule, risk *RiskReport, stopped <-chan struct{}) (hookDecision, error) {
	ap := Approval{
		ID:             newInterceptID("a"),
		ConversationID: call.Conversation,
		ToolName:       call.ToolName,
		ToolInput:      call.ToolInput,
		RuleID:         rule.ID,
		Risk:           risk,
		Status:         "pending",
		CreatedAt:      time.Now().UTC(),
	}
	wake := a.approvals.add(ap.ID)
	defer a.approvals.remove(ap.ID)
	interceptMu.Lock()
	list, err := a.loadApprovals()
	if err == nil {
		list = append(list, ap)
		err = a.files.WriteJSON(approvalsPath, list)
	}
	interceptMu.Unlock()
	if err != nil {
		return hookDecision{}, err
	}
	if payload, err := json.Marshal(ap); err == nil {
		a.hub.Publish(approvalsTopic, payload)
	}
	a.Broadcast("approval_requested", ap)
	if call.Conversation != "" && a.chat != nil {
		emitChatEvent(a.chat, a.hub, call.Conversation, ChatEvent{
			Kind:     ChatKindApproval,
			Text:     "Waiting for the operator to approve this " + call.ToolName + " call (rule " + ruleLabel(rule) + ").",
			Approval: &ChatApproval{ID: ap.ID, ToolName: call.ToolName, Input: call.ToolInput, Rule: ruleLabel(rule), Risk: risk},
		})
	}
	timeout := a.approvalTimeout
	if timeout <= 0 {
		timeout = DefaultApprovalTimeout
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case status := <-wake:
		if status == "approved" {
			return hookDecision{Decision: "allow"}, nil
		}
		return deny("The operator denied this " + call.ToolName + " call."), nil
	case <-t.C:
		a.expireApproval(ap.ID, "timeout")
		return deny(fmt.Sprintf("No operator decision within %s, so this %s call was not run. Ask the operator before trying it again.", timeout, call.ToolName)), nil
	case <-stopped:
		a.expireApproval(ap.ID, "stopped")
		return deny("The conversation was stopped while this " + call.ToolName + " call waited for approval."), nil
	case <-ctx.Done():
		a.expireApproval(ap.ID, "timeout")
		return deny("The approval request was abandoned."), nil
	}
}

func (a *API) expireApproval(id, by string) {
	interceptMu.Lock()
	defer interceptMu.Unlock()
	list, err := a.loadApprovals()
	if err != nil {
		return
	}
	for i := range list {
		if list[i].ID == id && list[i].Status == "pending" {
			list[i].Status = "expired"
			list[i].DecidedBy = by
			list[i].DecidedAt = time.Now().UTC().Format(time.RFC3339)
			if err := a.files.WriteJSON(approvalsPath, list); err != nil {
				slog.Warn("expiring an approval", "id", id, "err", err)
				return
			}
			if payload, err := json.Marshal(list[i]); err == nil {
				a.hub.Publish(approvalsTopic, payload)
			}
			return
		}
	}
}
