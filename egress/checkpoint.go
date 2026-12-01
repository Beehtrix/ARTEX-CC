package egress

import (
	"bytes"
	"io"
	"net/http"
	"strings"
)

const maxCheckpointPeek = 8 << 10

var checkpointMarkers = []struct{ provider, marker string }{
	{"cloudflare", "/cdn-cgi/challenge-platform/"},
	{"cloudflare", "<title>just a moment...</title>"},
	{"vercel", "vercel security checkpoint"},
	{"vercel", "/.well-known/vercel/security/request-challenge"},
	{"akamai", "/_sec/cp_challenge/"},
	{"perimeterx", "px-captcha"},
	{"datadome", "captcha-delivery.com"},
}

// botCheckpoint reports whether a 429/503 is a bot-mitigation challenge, which
// a retry cannot pass. CDN headers such as Server or Cf-Ray, or a Retry-After,
// are not evidence of one; only explicit mitigation headers or challenge
// markers in the first 8 KiB of the body are. A body it reads is put back.
func botCheckpoint(resp *http.Response) (provider string, ok bool) {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
		return "", false
	}
	switch {
	case headerIs(resp.Header, "Cf-Mitigated", "challenge"):
		return "cloudflare", true
	case len(resp.Header.Values("X-Vercel-Mitigated")) > 0:
		return "vercel", true
	case headerIs(resp.Header, "X-Amzn-Waf-Action", "challenge"), headerIs(resp.Header, "X-Amzn-Waf-Action", "captcha"):
		return "aws-waf", true
	}
	if resp.Body == nil || resp.Body == http.NoBody {
		return "", false
	}
	prefix, err := io.ReadAll(io.LimitReader(resp.Body, maxCheckpointPeek))
	resp.Body = &peekedBody{resp.Body, bytes.NewReader(prefix), err}
	lower := strings.ToLower(string(prefix))
	for _, m := range checkpointMarkers {
		if strings.Contains(lower, m.marker) {
			return m.provider, true
		}
	}
	return "", false
}

func headerIs(h http.Header, name, value string) bool {
	for _, v := range h.Values(name) {
		if strings.EqualFold(strings.TrimSpace(v), value) {
			return true
		}
	}
	return false
}

// peekedBody replays the peeked prefix, then any error the peek hit, then the
// rest of the body.
type peekedBody struct {
	io.ReadCloser
	prefix *bytes.Reader
	err    error
}

func (b *peekedBody) Read(p []byte) (int, error) {
	if b.prefix.Len() > 0 {
		return b.prefix.Read(p)
	}
	if b.err != nil {
		err := b.err
		b.err = nil
		return 0, err
	}
	return b.ReadCloser.Read(p)
}
