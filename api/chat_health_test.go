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
	bindTestRunner(t, r, store, NewHub())
	rec := &releaseRecorder{}
	r.SetClaimReleaser(rec.release)
	t.Cleanup(func() { r.StopAll(context.Background()) })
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
	if rl := evs[2].RateLimit; rl == nil || rl.Status != "rejected" || rl.ResetsAt != 4102462800 {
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
	if c, _ := store.Get(conv.ID); c.Status != ChatStatusIdle {
		t.Errorf("status after an operator stop = %s, want idle", c.Status)
	}
}

func TestRunnerReleasesClaimsAfterRepeatedErrorResults(t *testing.T) {
	result := `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"model_error","session_id":"s"}`
	r, store, rec := newHealthRunner(t, "while read line; do echo '"+result+"'; done\nsleep 30\n")
	conv, _ := store.Create(CreateConversationRequest{})
	if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= stuckErrorResults+1; i++ {
		want := min(max(i-stuckErrorResults, 0), 1)
		waitFor(t, func() bool { return rec.count() == want })
		if err := r.Send(conv.ID, "again"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool {
			c, _ := store.Get(conv.ID)
			return c.Health != nil && c.Health.ErrorResults == i && c.Status == ChatStatusIdle
		})
	}
	if err := r.Stop(conv.ID); err != nil {
		t.Fatal(err)
	}
	if n := rec.count(); n != 2 {
		t.Fatalf("released %d times, want once on entering stuck and once on exit", n)
	}
	if c, _ := store.Get(conv.ID); c.Health.TerminalReason != "model_error" {
		t.Errorf("terminal reason = %q", c.Health.TerminalReason)
	}
}

func TestObserveRefusalClearsOnCleanResult(t *testing.T) {
	store := newTestChatStore(t)
	r := NewRunner("claude", "", t.TempDir(), 1)
	bindTestRunner(t, r, store, NewHub())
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
	p, err := parseClaudeLine([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","utilization":"high","resetsAt":"soon","rateLimitType":7,"unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":4102462800},"odd":"x"}}}`))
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
		{"claude-opus-5", "claude-opus-5-5", true},
		{"claude-opus-5-5", "claude-opus-5-5[1m]", false},
		{"", "claude-opus-5-5", false},
		{"opusplan", "claude-sonnet-5-5", false},
		{"sonnet", "gateway-sonnet-large", false},
		{"claude-opus-5-5", "us.anthropic.claude-opus-5-5-v1", false},
	} {
		if got := modelMismatch(tc.requested, tc.actual); got != tc.want {
			t.Errorf("modelMismatch(%q, %q) = %v, want %v", tc.requested, tc.actual, got, tc.want)
		}
	}
}

func TestParseClaudeLineToleratesOddFieldTypes(t *testing.T) {
	p, err := parseClaudeLine([]byte(`{"type":"result","is_error":true,"api_error":{"kind":"x"},"api_error_type":["x"],"api_error_status":"429","terminal_reason":5,"session_id":"s"}`))
	if err != nil {
		t.Fatal(err)
	}
	if r := p.result; r == nil || !r.IsError || r.APIError != "" || r.APIErrorType != "" || r.APIErrorStatus != 0 || r.TerminalReason != "" {
		t.Errorf("odd result = %+v", p.result)
	}

	p, err = parseClaudeLine([]byte(`{"type":"result","is_error":true,"api_error":"usage_limit_reached","api_error_status":429.0,"session_id":"s"}`))
	if err != nil {
		t.Fatal(err)
	}
	if r := p.result; r == nil || r.APIErrorStatus != 429 || r.APIError != "usage_limit_reached" {
		t.Errorf("float status result = %+v", p.result)
	}

	p, err = parseClaudeLine([]byte(`{"type":"assistant","message":{"model":{"id":"x"},"stop_reason":{"why":"refusal"},"content":[{"type":"text","text":"hi"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.events) != 1 || p.refusal != "" || p.model != "" {
		t.Errorf("odd assistant = %+v", p)
	}

	p, err = parseClaudeLine([]byte(`{"type":"system","subtype":"api_retry","attempt":"1","max_retries":null,"retry_delay_ms":1.5e3,"error_status":"529","error":{"x":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r := p.retry; r == nil || r.Text != "API retry 0/0 in 1.5s" || r.APIErrorStatus != 0 || r.APIError != "" {
		t.Errorf("odd retry = %+v", p.retry)
	}
}

func TestParseRefusalWithoutCategory(t *testing.T) {
	p, err := parseClaudeLine([]byte(`{"type":"assistant","message":{"stop_reason":"refusal","stop_details":null,"content":[]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.refusal != "unspecified" {
		t.Fatalf("refusal = %q, want unspecified", p.refusal)
	}
}

func TestAssistantModelCatchesFallback(t *testing.T) {
	store := newTestChatStore(t)
	r := NewRunner("claude", "", t.TempDir(), 1)
	bindTestRunner(t, r, store, NewHub())
	conv, _ := store.Create(CreateConversationRequest{})
	if _, err := store.Update(conv.ID, func(c *Conversation) { c.Health = &ChatHealth{RequestedModel: "opus"} }); err != nil {
		t.Fatal(err)
	}
	rc := &runningConv{}
	r.handleLine(conv.ID, rc, []byte(`{"type":"system","subtype":"init","model":"claude-opus-5-5","session_id":"s"}`))
	if c, _ := store.Get(conv.ID); c.Health.ModelMismatch {
		t.Fatalf("health after init = %+v", c.Health)
	}
	r.handleLine(conv.ID, rc, []byte(`{"type":"assistant","message":{"model":"claude-sonnet-5-5","content":[]},"session_id":"s"}`))
	r.handleLine(conv.ID, rc, []byte(`{"type":"assistant","message":{"model":"<synthetic>","content":[]},"session_id":"s"}`))
	if c, _ := store.Get(conv.ID); c.Health.Model != "claude-sonnet-5-5" || !c.Health.ModelMismatch {
		t.Fatalf("health after fallback = %+v", c.Health)
	}
}

func TestCleanResultDropsRejectedRateLimit(t *testing.T) {
	store := newTestChatStore(t)
	r := NewRunner("claude", "", t.TempDir(), 1)
	bindTestRunner(t, r, store, NewHub())
	conv, _ := store.Create(CreateConversationRequest{})
	for _, line := range []string{
		`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":4102462800,"rateLimitType":"five_hour"}}`,
		`{"type":"result","is_error":false,"terminal_reason":"completed","session_id":"s"}`,
	} {
		p, _ := parseClaudeLine([]byte(line))
		r.observe(conv.ID, p)
	}
	if c, _ := store.Get(conv.ID); c.Health.RateLimit != nil {
		t.Fatalf("rate limit after a clean result = %+v", c.Health.RateLimit)
	}
}

func TestStartResetsStaleHealth(t *testing.T) {
	r, store, _ := newHealthRunner(t, "sleep 30\n")
	conv, _ := store.Create(CreateConversationRequest{})
	if _, err := store.Update(conv.ID, func(c *Conversation) {
		c.Health = &ChatHealth{
			RequestedModel: "opus",
			Model:          "claude-sonnet-5-5",
			ModelMismatch:  true,
			APIRetries:     4,
			LastRetryError: "overloaded",
			RateLimit:      &ChatRateLimit{Status: "rejected", ResetsAt: 946684800},
			Refusal:        "cyber",
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(context.Background(), conv.ID, "sonnet", "", ""); err != nil {
		t.Fatal(err)
	}
	c, _ := store.Get(conv.ID)
	h := c.Health
	if h.RequestedModel != "sonnet" || h.Model != "" || h.ModelMismatch || h.APIRetries != 0 || h.LastRetryError != "" || h.RateLimit != nil {
		t.Fatalf("health after start = %+v", h)
	}
	if h.Refusal != "cyber" {
		t.Errorf("refusal = %q, want it kept until a clean result", h.Refusal)
	}
}

func TestExitClearsRetries(t *testing.T) {
	retry := `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":500,"error_status":529,"error":"overloaded"}`
	r, store, _ := newHealthRunner(t, "echo '"+retry+"'\nsleep 0.2\n")
	conv, _ := store.Create(CreateConversationRequest{})
	if err := r.Start(context.Background(), conv.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !r.Running(conv.ID) })
	if evs, _ := store.Events(conv.ID, 0); len(evs) != 1 || evs[0].Kind != ChatKindAPIRetry {
		t.Fatalf("events = %+v", evs)
	}
	waitFor(t, func() bool {
		c, _ := store.Get(conv.ID)
		return c.Status == ChatStatusIdle && c.Health.APIRetries == 0 && c.Health.LastRetryError == ""
	})
}
