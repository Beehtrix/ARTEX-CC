package mcpserver

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

type wrapupStore struct {
	tools.Store
	mu    sync.Mutex
	level string
	reads int
}

func (s *wrapupStore) GetWrapup(context.Context, int64) (*tools.Wrapup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return &tools.Wrapup{Level: s.level, Reason: "near", Window: tools.WindowManual}, nil
}

func (s *wrapupStore) set(level string) {
	s.mu.Lock()
	s.level = level
	s.mu.Unlock()
}

func (s *wrapupStore) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func resultTexts(t *testing.T, res *mcp.CallToolResult) []string {
	t.Helper()
	var out []string
	for _, c := range res.Content {
		tc, ok := c.(mcp.TextContent)
		if !ok {
			t.Fatalf("content %T is not text", c)
		}
		out = append(out, tc.Text)
	}
	return out
}

func TestHandlerAppendsWrapupNotice(t *testing.T) {
	t.Parallel()
	st := &wrapupStore{level: tools.WrapupNone}
	cache := newWrapupCache(st, func() int64 { return 1 })
	clock := time.Now()
	cache.now = func() time.Time { return clock }
	ok := makeHandlerWithNotifier(tools.Tool{Name: "ping", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "pong"}, nil
	}}, nil, cache)
	fail := makeHandlerWithNotifier(tools.Tool{Name: "boom", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "bad input", IsError: true}, nil
	}}, nil, cache)
	call := func(h server.ToolHandlerFunc) *mcp.CallToolResult {
		res, err := h(context.Background(), mcp.CallToolRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	if got := resultTexts(t, call(ok)); len(got) != 1 || got[0] != "pong" {
		t.Fatalf("at none: %q", got)
	}
	for _, level := range []string{tools.WrapupSoft, tools.WrapupHard} {
		st.set(level)
		clock = clock.Add(wrapupTTL)
		got := resultTexts(t, call(ok))
		if len(got) != 2 || got[0] != "pong" || got[1] != tools.WrapupNotice(level) {
			t.Errorf("at %s: %q", level, got)
		}
		res := call(fail)
		if got := resultTexts(t, res); !res.IsError || len(got) != 2 || got[1] != tools.WrapupNotice(level) {
			t.Errorf("error result at %s: %q", level, got)
		}
	}
	st.set(tools.WrapupNone)
	clock = clock.Add(wrapupTTL)
	if got := resultTexts(t, call(ok)); len(got) != 1 {
		t.Errorf("after clear: %q", got)
	}
}

func TestHandlerWithoutEngagementAddsNoNotice(t *testing.T) {
	t.Parallel()
	h := makeHandlerWithNotifier(tools.Tool{Name: "ping", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "pong"}, nil
	}}, nil, nil)
	res, err := h(context.Background(), mcp.CallToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := resultTexts(t, res); len(got) != 1 {
		t.Errorf("no cache: %q", got)
	}
}

func TestWrapupCacheRefreshesAfterTTL(t *testing.T) {
	t.Parallel()
	st := &wrapupStore{level: tools.WrapupNone}
	explorationID := int64(1)
	cache := newWrapupCache(st, func() int64 { return explorationID })
	clock := time.Now()
	cache.now = func() time.Time { return clock }
	ctx := context.Background()

	cache.level(ctx)
	st.set(tools.WrapupSoft)
	for range 5 {
		if got := cache.level(ctx); got != tools.WrapupNone {
			t.Fatalf("within the TTL the cache read %s", got)
		}
	}
	if n := st.readCount(); n != 1 {
		t.Errorf("%d reads within the TTL, want 1", n)
	}
	clock = clock.Add(wrapupTTL - time.Millisecond)
	if got := cache.level(ctx); got != tools.WrapupNone {
		t.Errorf("just before the TTL = %s", got)
	}
	clock = clock.Add(time.Millisecond)
	if got := cache.level(ctx); got != tools.WrapupSoft {
		t.Errorf("after the TTL = %s", got)
	}

	st.set(tools.WrapupHard)
	cache.invalidate()
	if got := cache.level(ctx); got != tools.WrapupHard {
		t.Errorf("after invalidate = %s", got)
	}
	reads := st.readCount()
	explorationID = 2
	cache.level(ctx)
	if st.readCount() != reads+1 {
		t.Error("switching engagement did not refetch")
	}
	explorationID = 0
	if got := cache.level(ctx); got != tools.WrapupNone {
		t.Errorf("without an engagement = %s", got)
	}
}

func TestRequestWrapupShowsItsOwnNotice(t *testing.T) {
	t.Parallel()
	st := &wrapupStore{level: tools.WrapupNone}
	cache := newWrapupCache(st, func() int64 { return 1 })
	h := makeHandlerWithNotifier(tools.Tool{Name: "request_wrapup", Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		st.set(tools.WrapupSoft)
		return tools.Result{Content: "{}"}, nil
	}}, nil, cache)
	cache.level(context.Background())
	res, err := h(context.Background(), mcp.CallToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := resultTexts(t, res); len(got) != 2 {
		t.Errorf("request_wrapup result = %q, want the notice without waiting for the TTL", got)
	}
}

func TestServerAppendsNoticeOverMCP(t *testing.T) {
	t.Parallel()
	st := &wrapupStore{level: tools.WrapupHard}
	reg := tools.NewRegistry()
	reg.Register(tools.Tool{Name: "ping", Schema: map[string]any{"type": "object"}, Run: func(context.Context, json.RawMessage) (tools.Result, error) {
		return tools.Result{Content: "pong"}, nil
	}})
	srv := New(reg, WithEngagement(st, 1, 1))
	msg := srv.MCPServer().HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping","arguments":{}}}`))
	resp, ok := msg.(mcp.JSONRPCResponse)
	if !ok {
		t.Fatalf("response %T", msg)
	}
	res, ok := resp.Result.(*mcp.CallToolResult)
	if !ok {
		t.Fatalf("result %T", resp.Result)
	}
	if got := resultTexts(t, res); len(got) != 2 || got[1] != tools.WrapupNotice(tools.WrapupHard) {
		t.Errorf("tools/call at hard = %q", got)
	}
}
