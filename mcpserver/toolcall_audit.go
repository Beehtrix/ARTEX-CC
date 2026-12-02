package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
	"github.com/mark3labs/mcp-go/mcp"
)

const (
	errInvalidArguments = "invalid_arguments"
	errToolError        = "tool_error"
	errGoError          = "_OTHER"

	toolUseIDMeta = "claudecode/toolUseId"
)

// toolCallAudit writes one artex.tool_call record per MCP tool call to the
// agent stream.
type toolCallAudit struct {
	emit tools.AuditEmitter
	key  []byte
	// claudeSession is the Claude Code session id a stdio serve was spawned
	// with. Claude Code does not update it after /clear, and after --continue
	// it may be the first session's id.
	claudeSession string
	engagement    func() (taskID, explorationID int64)
}

func newToolCallAudit(emit tools.AuditEmitter, key []byte, claudeSession string, engagement func() (int64, int64)) *toolCallAudit {
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	return &toolCallAudit{emit: emit, key: key, claudeSession: claudeSession, engagement: engagement}
}

func (a *toolCallAudit) record(ctx context.Context, t tools.Tool, req mcp.CallToolRequest, args json.RawMessage, errType string, start time.Time) {
	if a == nil {
		return
	}
	attrs := map[string]any{
		"gen_ai.operation.name":            "execute_tool",
		"gen_ai.tool.name":                 t.Name,
		"artex.tool.mutating":              !t.ReadOnly,
		"artex.duration_ns":                time.Since(start).Nanoseconds(),
		"artex.attribution.identity_trust": "none",
	}
	if args != nil {
		attrs["artex.tool.args_hmac"] = audit.HMAC(a.key, args)
		if id := intentID(args); id > 0 {
			attrs["artex.intent_id"] = id
		}
	}
	if meta := req.Params.Meta; meta != nil {
		if id, ok := meta.AdditionalFields[toolUseIDMeta].(string); ok && id != "" {
			attrs["gen_ai.tool.call.id"] = id
		}
	}
	if name := tools.IdentityName(ctx); name != "" {
		attrs["artex.identity"] = name
		attrs["artex.attribution.identity_source"] = "x_artex_identity"
		attrs["artex.attribution.identity_trust"] = "verified"
	}
	if a.claudeSession != "" {
		attrs["session.id"] = a.claudeSession
		attrs["artex.attribution.session_id_source"] = "env.CLAUDE_CODE_SESSION_ID"
		attrs["artex.attribution.session_id_trust"] = "reported"
	}
	if sid := callerSessionID(ctx); sid != "" {
		attrs["mcp.session.id"] = audit.HMAC(a.key, []byte(sid))
	}
	if a.engagement != nil {
		taskID, explorationID := a.engagement()
		if taskID > 0 {
			attrs["artex.task_id"] = taskID
		}
		if explorationID > 0 {
			attrs["artex.exploration_id"] = explorationID
		}
	}

	ev := audit.Event{Time: start, Severity: audit.SeverityInfo, Name: audit.EventToolCall, Body: t.Name + " ok", Attrs: attrs}
	if errType != "" {
		ev.Severity = audit.SeverityWarn
		ev.Body = t.Name + " failed: " + errType
		attrs["error.type"] = errType
	}
	if err := a.emit.Emit(audit.StreamAgent, ev); err != nil {
		slog.Warn("could not record tool call in the audit log", "tool", t.Name, "err", err)
	}
}

func intentID(args json.RawMessage) int64 {
	if !strings.Contains(string(args), `"intent_id"`) {
		return 0
	}
	var a struct {
		IntentID json.Number `json:"intent_id"`
	}
	if json.Unmarshal(args, &a) != nil {
		return 0
	}
	id, _ := a.IntentID.Int64()
	return id
}
