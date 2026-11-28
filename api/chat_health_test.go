package api

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/identity"
)

type releaseRecorder struct {
	mu      sync.Mutex
	holders []string
}

func (rr *releaseRecorder) release(_ context.Context, holder string) (int64, error) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	rr.holders = append(rr.holders, holder)
	return 1, nil
}

func (rr *releaseRecorder) snapshot() []string {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return append([]string(nil), rr.holders...)
}

func (rr *releaseRecorder) count() int {
	return len(rr.snapshot())
}

func newHealthRunner(t *testing.T, script string) (*Runner, *ChatStore, *releaseRecorder) {
	t.Helper()
	dataDir := t.TempDir()
	base, err := WriteMCPConfig(dataDir, "localhost:9400", "tok")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := identity.NewSigner(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	store := newTestChatStore(t)
	r := NewRunner(writeFakeClaude(t, script), base, dataDir, 2)
	r.SetIdentitySigner(signer)
	r.Bind(store, NewHub())
	rec := &releaseRecorder{}
	r.SetClaimReleaser(rec.release)
	t.Cleanup(r.StopAll)
	return r, store, rec
}

func TestRunnerReplaysUsageLimitStream(t *testing.T) {
	fixture, err := filepath.Abs("testdata/claude_stream_limit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	r, store, rec := newHealthRunner(t, "read line\ncat "+fixture+"\nsleep 30\n")
	conv, _ := store.Create(CreateConversationRequest{})
	if err := r.Start(context.Background(), conv.ID, "sonnet", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.Send(conv.ID, "go"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		c, _ := store.Get(conv.ID)
		return c.Status == ChatStatusLimited
	})
	waitFor(t, func() bool { return rec.count() == 1 })
	if !r.Running(conv.ID) {
		t.Error("the runner must not kill a limited conversation's process")
	}
	if got := rec.snapshot()[0]; got != "id:chat/"+conv.ID {
		t.Errorf("released %q, want the conversation's identity holder", got)
	}

	evs, _ := store.Events(conv.ID, 0)
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, e.Kind)
	}
	if got, want := strings.Join(kinds, ","), "rate_limit,api_retry,rate_limit,text,result"; got != want {
		t.Fatalf("kinds = %s, want %s", got, want)
	}
	if rl := evs[0].RateLimit; rl == nil || rl.Status != "allowed_warning" || rl.RateLimitType != "seven_day" {
		t.Errorf("warning event = %+v", evs[0].RateLimit)
	}
	if e := evs[1]; e.APIError != "overloaded" || e.APIErrorStatus != 529 || e.Text != "API retry 1/10 in 1.2s" {
		t.Errorf("retry event = %+v", e)
	}
	if rl := evs[2].RateLimit; rl == nil || rl.Status != "rejected" || rl.ResetsAt != 1795630800 {
		t.Errorf("rejected event = %+v", evs[2].RateLimit)
	}
	if e := evs[4]; !e.IsError || e.TerminalReason != "api_error" || e.APIError != "usage_limit_reached" || e.APIErrorStatus != 429 || e.APIErrorType != "rate_limit_error" {
		t.Errorf("result event = %+v", e)
	}

	c, _ := store.Get(conv.ID)
	h := c.Health
	if h == nil {
		t.Fatal("no health recorded")
	}
	if h.RequestedModel != "sonnet" || h.Model != "claude-opus-5-5" || !h.ModelMismatch {
		t.Errorf("model health = %+v", h)
	}
	if h.TerminalReason != "api_error" || h.APIError != "usage_limit_reached" || h.ErrorResults != 1 || h.APIRetries != 0 {
		t.Errorf("result health = %+v", h)
	}
	if h.RateLimit == nil || h.RateLimit.Status != "rejected" || h.RateLimit.Windows["five_hour"].Utilization != 1 {
		t.Errorf("rate limit health = %+v", h.RateLimit)
	}

	if err := r.Stop(conv.ID); err != nil {
		t.Fatal(err)
	}
	if c, _ := store.Get(conv.ID); c.Status != ChatStatusLimited {
		t.Errorf("status after stop = %s, want limited to stay", c.Status)
	}
}

func TestRunnerReleasesClaimsAfterRepeatedErrorResults(t *testing.T) {
	result := `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"model_error","session_id":"s"}`
	r, store, rec := newHealthRunner(t, "while read line; do echo '"+result+"'; done\nsleep 30\n")
	conv, _ := store.Create(CreateConversationRequest{})
	if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= stuckErrorResults; i++ {
		if rec.count() != 0 {
			t.Fatalf("released after %d error results", i-1)
		}
		if err := r.Send(conv.ID, "again"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool {
			c, _ := store.Get(conv.ID)
			return c.Health != nil && c.Health.ErrorResults == i && c.Status == ChatStatusIdle
		})
	}
	waitFor(t, func() bool { return rec.count() == 1 })
	if c, _ := store.Get(conv.ID); c.Health.TerminalReason != "model_error" {
		t.Errorf("terminal reason = %q", c.Health.TerminalReason)
	}
}

func TestObserveRefusalClearsOnCleanResult(t *testing.T) {
	store := newTestChatStore(t)
	r := NewRunner("claude", "", t.TempDir(), 1)
	r.Bind(store, NewHub())
	conv, _ := store.Create(CreateConversationRequest{})

	refusal := `{"type":"assistant","message":{"model":"<synthetic>","role":"assistant","stop_details":{"type":"refusal","category":"cyber"},"stop_reason":"refusal","content":[{"type":"text","text":"API Error: safeguards flagged this message."}]},"session_id":"s","error":"invalid_request","is_api_error_message":true}`
	for _, line := range []string{
		refusal,
		`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","stop_reason":"refusal","session_id":"s"}`,
	} {
		p, err := parseClaudeLine([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		r.observe(conv.ID, p)
	}
	if c, _ := store.Get(conv.ID); c.Health.Refusal != "cyber" || c.Health.ErrorResults != 1 {
		t.Fatalf("health after refusal = %+v", c.Health)
	}

	p, _ := parseClaudeLine([]byte(`{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","session_id":"s"}`))
	r.observe(conv.ID, p)
	if c, _ := store.Get(conv.ID); c.Health.Refusal != "" || c.Health.ErrorResults != 0 || c.Health.TerminalReason != "" {
		t.Fatalf("health after clean result = %+v", c.Health)
	}
}

func TestParseRateLimitInfoDropsMisshapenFields(t *testing.T) {
	p, err := parseClaudeLine([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","utilization":"high","resetsAt":"soon","rateLimitType":7,"unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":1795630800},"odd":"x"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	rl := p.rateLimit
	if rl == nil || rl.Status != "allowed" || rl.Utilization != nil || rl.ResetsAt != 0 || rl.RateLimitType != "" {
		t.Fatalf("rate limit = %+v", rl)
	}
	if len(rl.Windows) != 1 || rl.Windows["five_hour"].Utilization != 0.4 {
		t.Fatalf("windows = %+v", rl.Windows)
	}
	if p, _ := parseClaudeLine([]byte(`{"type":"rate_limit_event","rate_limit_info":{"utilization":0.5}}`)); p.rateLimit != nil {
		t.Fatalf("rate limit without status = %+v", p.rateLimit)
	}
}

func TestModelMismatch(t *testing.T) {
	for _, tc := range []struct {
		requested, actual string
		want              bool
	}{
		{"sonnet", "claude-sonnet-5-5", false},
		{"opus[1m]", "claude-opus-5-5[1m]", false},
		{"claude-opus-4-8", "claude-opus-4-8", false},
		{"sonnet", "claude-opus-5-5", true},
		{"claude-opus-5-5", "claude-opus-4-8", true},
		{"", "claude-opus-5-5", false},
	} {
		if got := modelMismatch(tc.requested, tc.actual); got != tc.want {
			t.Errorf("modelMismatch(%q, %q) = %v, want %v", tc.requested, tc.actual, got, tc.want)
		}
	}
}
