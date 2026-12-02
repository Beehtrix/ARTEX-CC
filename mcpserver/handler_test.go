package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func TestHandlerPassesSessionIDToTools(t *testing.T) {
	t.Parallel()
	var got string
	h := makeHandlerWithNotifier(tools.Tool{
		Name: "whoami",
		Run: func(ctx context.Context, _ json.RawMessage) (tools.Result, error) {
			got = tools.SessionID(ctx)
			return tools.Result{}, nil
		},
	}, nil, nil, nil)
	srv := server.NewMCPServer("t", "0")

	cases := []struct {
		session server.ClientSession
		check   func(string) bool
	}{
		{nil, func(id string) bool { return id == "" }},
		{server.NewInProcessSession("http-abc", nil), func(id string) bool { return id == "http-abc" }},
		{server.NewInProcessSession("stdio", nil), func(id string) bool {
			return id == stdioSessionID && strings.HasPrefix(id, "stdio-") && len(id) > len("stdio-")
		}},
	}
	for _, c := range cases {
		ctx := context.Background()
		if c.session != nil {
			ctx = srv.WithContext(ctx, c.session)
		}
		if _, err := h(ctx, mcp.CallToolRequest{}); err != nil {
			t.Fatal(err)
		}
		if !c.check(got) {
			t.Errorf("session %v: tool saw session ID %q", c.session, got)
		}
	}
}

func TestToolCallHookSeesIdentityAndCallEnd(t *testing.T) {
	t.Parallel()
	var events []string
	reg := tools.NewRegistry()
	reg.Register(tools.Tool{Name: "ping", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		events = append(events, "run")
		return tools.Result{Content: "pong"}, nil
	}})
	srv := New(reg, WithToolCallHook(func(identity string) func() {
		events = append(events, "start "+identity)
		return func() { events = append(events, "end "+identity) }
	}))
	ctx := tools.WithIdentity(context.Background(), "chat/one")
	srv.MCPServer().HandleMessage(ctx, json.RawMessage(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping","arguments":{}}}`))
	if got := strings.Join(events, ", "); got != "start chat/one, run, end chat/one" {
		t.Errorf("hook events = %q", got)
	}
}
