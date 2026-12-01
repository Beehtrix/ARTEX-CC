package api

import (
	"context"
	"slices"
	"testing"
)

func TestRunnerRecordsTurnCostPerProcess(t *testing.T) {
	result := func(cost string) string {
		return `echo '{"type":"result","is_error":false,"result":"ok","total_cost_usd":` + cost + `}'`
	}
	bin := writeFakeClaude(t, "read line\n"+result("1.0")+"\n"+result("1.5")+"\nread line\n")
	store := newTestChatStore(t)
	r := NewRunner(bin, "/tmp/mcp.json", t.TempDir(), 1)
	bindTestRunner(t, r, store, NewHub())
	conv, _ := store.Create(CreateConversationRequest{})
	turns := func() []float64 {
		evs, _ := store.Events(conv.ID, 0)
		var out []float64
		for _, e := range evs {
			if e.Kind == ChatKindResult && e.Usage != nil && e.Usage.TurnCostUSD != nil {
				out = append(out, *e.Usage.TurnCostUSD)
			}
		}
		return out
	}
	for range 2 {
		n := len(turns())
		if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
			t.Fatal(err)
		}
		if err := r.Send(conv.ID, "go"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return len(turns()) == n+2 })
		r.Stop(conv.ID)
	}
	if got := turns(); !slices.Equal(got, []float64{1.0, 0.5, 1.0, 0.5}) {
		t.Fatalf("turn costs = %v, want each process counted from zero", got)
	}
}
