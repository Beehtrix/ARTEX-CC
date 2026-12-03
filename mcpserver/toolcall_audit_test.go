package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
	"github.com/mark3labs/mcp-go/server"
)

type recordingEmitter struct {
	mu     sync.Mutex
	events []audit.Event
}

func (r *recordingEmitter) Emit(stream audit.Stream, ev audit.Event) error {
	if stream != audit.StreamAgent {
		return errors.New("unexpected stream " + string(stream))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	return nil
}

func (r *recordingEmitter) Alert(stream audit.Stream, a audit.Alert) error {
	return r.Emit(stream, a.Event())
}

func (r *recordingEmitter) toolCalls() []audit.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []audit.Event
	for _, ev := range r.events {
		if ev.Name == audit.EventToolCall {
			out = append(out, ev)
		}
	}
	return out
}

func callTool(srv *Server, ctx context.Context, msg string) {
	srv.MCPServer().HandleMessage(ctx, json.RawMessage(msg))
}

func TestToolCallAuditRecordsEveryCall(t *testing.T) {
	t.Parallel()
	key := []byte("0123456789abcdef0123456789abcdef")
	reg := tools.NewRegistry()
	reg.Register(tools.Tool{Name: "claim", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "ok"}, nil
	}})
	reg.Register(tools.Tool{Name: "look", ReadOnly: true, Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "nope", IsError: true}, nil
	}})
	reg.Register(tools.Tool{Name: "crash", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{}, errors.New("db down")
	}})
	em := &recordingEmitter{}
	srv := New(reg, WithAudit(em), WithAuditKey(key), WithClaudeSessionID("cc-session-1"))

	ctx := tools.WithIdentity(context.Background(), "chat/one")
	ctx = srv.MCPServer().WithContext(ctx, server.NewInProcessSession("http-abc", nil))
	callTool(srv, ctx, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"claim","arguments":{"intent_id":42,"note":"x"},"_meta":{"claudecode/toolUseId":"toolu_01"}}}`)
	callTool(srv, context.Background(), `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"look","arguments":{}}}`)
	callTool(srv, context.Background(), `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"crash","arguments":{}}}`)

	evs := em.toolCalls()
	if len(evs) != 3 {
		t.Fatalf("got %d tool_call events, want 3: %+v", len(evs), evs)
	}

	ok := evs[0]
	if ok.Severity != audit.SeverityInfo {
		t.Errorf("ok call severity = %v", ok.Severity)
	}
	want := map[string]any{
		"gen_ai.operation.name":               "execute_tool",
		"gen_ai.tool.name":                    "claim",
		"gen_ai.tool.call.id":                 "toolu_01",
		"artex.tool.mutating":                 true,
		"artex.tool.args_hmac":                audit.HMAC(key, []byte(`{"intent_id":42,"note":"x"}`)),
		"artex.intent_id":                     int64(42),
		"artex.identity":                      "chat/one",
		"artex.attribution.identity_source":   "x_artex_identity",
		"artex.attribution.identity_trust":    "verified",
		"session.id":                          "cc-session-1",
		"artex.attribution.session_id_source": "env.CLAUDE_CODE_SESSION_ID",
		"artex.attribution.session_id_trust":  "reported",
		"mcp.session.id":                      audit.HMAC(key, []byte("http-abc")),
	}
	for k, v := range want {
		if ok.Attrs[k] != v {
			t.Errorf("%s = %#v, want %#v", k, ok.Attrs[k], v)
		}
	}
	if _, set := ok.Attrs["error.type"]; set {
		t.Errorf("ok call has error.type %v", ok.Attrs["error.type"])
	}
	if d, _ := ok.Attrs["artex.duration_ns"].(int64); d <= 0 {
		t.Errorf("artex.duration_ns = %v", ok.Attrs["artex.duration_ns"])
	}

	toolErr := evs[1]
	if toolErr.Severity != audit.SeverityWarn || toolErr.Attrs["error.type"] != errToolError {
		t.Errorf("tool error: severity %v, error.type %v", toolErr.Severity, toolErr.Attrs["error.type"])
	}
	if toolErr.Attrs["artex.tool.mutating"] != false {
		t.Errorf("read-only tool marked mutating")
	}
	if toolErr.Attrs["artex.attribution.identity_trust"] != "none" {
		t.Errorf("call without identity: identity_trust %v", toolErr.Attrs["artex.attribution.identity_trust"])
	}
	if _, set := toolErr.Attrs["artex.identity"]; set {
		t.Error("call without identity carries artex.identity")
	}

	goErr := evs[2]
	if goErr.Severity != audit.SeverityWarn || goErr.Attrs["error.type"] != errGoError {
		t.Errorf("go error: severity %v, error.type %v", goErr.Severity, goErr.Attrs["error.type"])
	}
	if strings.Contains(goErr.Body, "db down") {
		t.Errorf("body carries the error message: %q", goErr.Body)
	}
}

func TestToolCallAuditWithoutSpawnSession(t *testing.T) {
	t.Parallel()
	reg := tools.NewRegistry()
	reg.Register(tools.Tool{Name: "ping", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "pong"}, nil
	}})
	em := &recordingEmitter{}
	srv := New(reg, WithAudit(em))
	callTool(srv, context.Background(), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping","arguments":{}}}`)
	evs := em.toolCalls()
	if len(evs) != 1 {
		t.Fatalf("got %d events", len(evs))
	}
	for _, k := range []string{"session.id", "artex.attribution.session_id_source", "gen_ai.tool.call.id", "artex.intent_id", "mcp.session.id"} {
		if _, set := evs[0].Attrs[k]; set {
			t.Errorf("%s set without a source: %v", k, evs[0].Attrs[k])
		}
	}
	if h, _ := evs[0].Attrs["artex.tool.args_hmac"].(string); len(h) != 32 {
		t.Errorf("args_hmac without a configured key = %q", h)
	}
}

func TestToolCallAuditKeepsArgumentsOutOfTheFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log, err := audit.Open(audit.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	reg.Register(tools.Tool{Name: "store_credential", Run: func(_ context.Context, in json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "rejected " + string(in), IsError: true}, nil
	}})
	srv := New(reg, WithAudit(log), WithAuditKey([]byte("k")))
	const secret = "hunter2-S3cret-Passw0rd"
	callTool(srv, context.Background(), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"store_credential","arguments":{"username":"admin","password":"`+secret+`"}}}`)
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "agent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) || strings.Contains(string(data), "admin") {
		t.Fatalf("argument content reached the audit file:\n%s", data)
	}
	var calls int
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		if rec["event_name"] == audit.EventToolCall {
			calls++
			if rec["severity_text"] != "WARN" || rec["error.type"] != errToolError {
				t.Errorf("failed call record: %v", rec)
			}
		}
	}
	if calls != 1 {
		t.Errorf("got %d tool_call records, want 1", calls)
	}
}

func BenchmarkToolCallAudit(b *testing.B) {
	reg := tools.NewRegistry()
	reg.Register(tools.Tool{Name: "graph_overview", ReadOnly: true, Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "{}"}, nil
	}})
	msg := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"graph_overview","arguments":{}}}`)
	run := func(b *testing.B, srv *Server) {
		ctx := context.Background()
		b.ReportAllocs()
		for b.Loop() {
			srv.MCPServer().HandleMessage(ctx, msg)
		}
	}
	b.Run("off", func(b *testing.B) { run(b, New(reg)) })
	b.Run("file", func(b *testing.B) {
		log, err := audit.Open(audit.Options{Dir: b.TempDir()})
		if err != nil {
			b.Fatal(err)
		}
		defer log.Close()
		run(b, New(reg, WithAudit(log)))
	})
}
