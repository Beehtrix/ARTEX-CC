package egress

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestBotCheckpointDetection(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		for _, tc := range []struct {
			name, body, want string
			h                http.Header
		}{
			{name: "cf-mitigated", h: http.Header{"Cf-Mitigated": {" Challenge "}}, want: "cloudflare"},
			{name: "vercel header", h: http.Header{"X-Vercel-Mitigated": {"deny"}}, want: "vercel"},
			{name: "aws waf challenge", h: http.Header{"X-Amzn-Waf-Action": {"challenge"}}, want: "aws-waf"},
			{name: "aws waf captcha", h: http.Header{"X-Amzn-Waf-Action": {"CAPTCHA"}}, want: "aws-waf"},
			{name: "cloudflare title", body: "<html><head><title>Just a moment...</title>", want: "cloudflare"},
			{name: "cloudflare script", body: `<script src="/cdn-cgi/challenge-platform/h/b/orchestrate/jsch/v1"></script>`, want: "cloudflare"},
			{name: "vercel title", body: "<title>Vercel Security Checkpoint</title>", want: "vercel"},
			{name: "akamai", body: `<script src="/_sec/cp_challenge/sec-4-4.js"></script>`, want: "akamai"},
			{name: "perimeterx", body: `<div id="px-captcha"></div>`, want: "perimeterx"},
			{name: "datadome", body: `<script src="https://ct.captcha-delivery.com/c.js"></script>`, want: "datadome"},
			{name: "plain rate limit", h: http.Header{"Retry-After": {"1"}}, body: "Too Many Requests"},
			{name: "cloudflare CDN only", h: http.Header{"Server": {"cloudflare"}, "Cf-Ray": {"1"}}, body: "<title>503 Service Unavailable</title>"},
			{name: "cf-mitigated not challenge", h: http.Header{"Cf-Mitigated": {"block"}}},
			{name: "aws waf block", h: http.Header{"X-Amzn-Waf-Action": {"block"}}},
			{name: "generic JS page", body: "Please enable JavaScript to continue"},
		} {
			t.Run(http.StatusText(code)+"/"+tc.name, func(t *testing.T) {
				resp := &http.Response{StatusCode: code, Header: tc.h, Body: io.NopCloser(strings.NewReader(tc.body))}
				if resp.Header == nil {
					resp.Header = http.Header{}
				}
				got, ok := botCheckpoint(resp)
				if got != tc.want || ok != (tc.want != "") {
					t.Fatalf("botCheckpoint = %q, %v; want %q", got, ok, tc.want)
				}
				if b, err := io.ReadAll(resp.Body); err != nil || string(b) != tc.body {
					t.Fatalf("body = %q, %v; want %q", b, err, tc.body)
				}
			})
		}
	}
}

func TestBotCheckpointOtherStatuses(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusForbidden, http.StatusInternalServerError} {
		resp := &http.Response{StatusCode: code, Header: http.Header{"Cf-Mitigated": {"challenge"}}, Body: io.NopCloser(strings.NewReader("Just a moment..."))}
		if p, ok := botCheckpoint(resp); ok {
			t.Errorf("status %d: detected %q", code, p)
		}
	}
}

func TestBotCheckpointPeekBounded(t *testing.T) {
	want := strings.Repeat("x", maxCheckpointPeek) + "<title>Just a moment...</title>"
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(want))}
	if p, ok := botCheckpoint(resp); ok {
		t.Fatalf("marker past the peek detected: %q", p)
	}
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != want {
		t.Fatalf("body not preserved: len %d, err %v", len(b), err)
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestBotCheckpointPeekKeepsReadError(t *testing.T) {
	wantErr := errors.New("read failed")
	resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(io.MultiReader(strings.NewReader("partial"), failingReader{wantErr}))}
	if _, ok := botCheckpoint(resp); ok {
		t.Fatal("unexpected checkpoint")
	}
	b, err := io.ReadAll(resp.Body)
	if string(b) != "partial" || !errors.Is(err, wantErr) {
		t.Fatalf("body = %q, err = %v; want partial and the read error", b, err)
	}
}

func TestBotCheckpointNotRetried(t *testing.T) {
	for _, tc := range []struct {
		name, header, value, body string
		checkpoint                bool
	}{
		{"cf-mitigated", "Cf-Mitigated", "challenge", "", true},
		{"cloudflare interstitial", "", "", "<title>Just a moment...</title>", true},
		{"ordinary 429", "", "", "slow down", false},
	} {
		for _, shared := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				p := testOpen
				p.MaxRetries = 2
				g := New(p, WithTaskKey(testTaskKey))
				srv := testServer(t, 0, func(_ int64, w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Retry-After", "0")
					if tc.header != "" {
						w.Header().Set(tc.header, tc.value)
					}
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = io.WriteString(w, tc.body)
				})
				ctx := context.Background()
				if shared {
					ctx = taskCtx("t1")
				}
				code, body := doReq(t, g, ctx, http.MethodGet, srv.URL)
				if code != http.StatusTooManyRequests || body != tc.body {
					t.Fatalf("response = %d %q; want 429 %q", code, body, tc.body)
				}
				want := int64(1)
				if !tc.checkpoint {
					want += int64(p.MaxRetries)
				}
				if n := srv.hits.Load(); n != want {
					t.Errorf("attempts = %d; want %d", n, want)
				}
				if tc.checkpoint && !g.host(HostKey(parseURL(t, srv.URL))).notBefore.IsZero() {
					t.Error("checkpoint paused the host")
				}
				for _, s := range g.Snapshot() {
					if s.Inflight != 0 {
						t.Errorf("slots still held: %+v", s)
					}
				}
			})
		}
	}
}
