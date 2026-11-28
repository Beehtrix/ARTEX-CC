package traffic

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

const secretURL = "https://bob:hunter2@api.example.test/v1/reset/Zq9xW2mN4bV7cX1zL8kJ3hG6/keys/apikey_PLACEHOLDER0000000000000000?token=s3cr3t-tok&id=7&bare-secret#frag-secret"

const redactedSecretURL = "https://api.example.test/v1/reset/{token}/keys/{token}?token=REDACTED&id=REDACTED&REDACTED"

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func assertRedacted(t *testing.T, out, msg string) {
	t.Helper()
	if !strings.Contains(out, msg) {
		t.Fatalf("no %q logged: %s", msg, out)
	}
	for _, secret := range []string{"hunter2", "bob", "Zq9xW2mN4bV7cX1zL8kJ3hG6", "apikey_PLACEHOLDER", "s3cr3t-tok", "bare-secret", "frag-secret"} {
		if strings.Contains(out, secret) {
			t.Errorf("log carries %q: %s", secret, out)
		}
	}
	for _, want := range []string{"host=api.example.test", redactedSecretURL} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
}

func assertStepError(t *testing.T, out string) {
	t.Helper()
	for _, want := range []string{`step="writing index"`, "err=", "no such table: exchanges"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
}

func dropExchanges(t *testing.T, tr *Traffic) {
	t.Helper()
	if _, err := tr.DB().Exec(`DROP TABLE exchanges`); err != nil {
		t.Fatal(err)
	}
}

func TestRecordLogsRedactedURL(t *testing.T) {
	u, _ := url.Parse(secretURL)
	view := requestView{method: "GET", url: u, proto: "HTTP/1.1", header: http.Header{}}

	t.Run("recorded", func(t *testing.T) {
		tr := openTestTraffic(t)
		buf := captureLogs(t)
		tr.recordViews(view, responseView{status: 200, header: http.Header{}}, nil)
		assertRedacted(t, buf.String(), "exchange recorded")
	})

	t.Run("record failed", func(t *testing.T) {
		tr := openTestTraffic(t)
		dropExchanges(t, tr)
		buf := captureLogs(t)
		tr.recordViews(view, responseView{status: 200, header: http.Header{}}, nil)
		assertRedacted(t, buf.String(), "failed to record exchange")
		assertStepError(t, buf.String())
	})

	t.Run("stream failed", func(t *testing.T) {
		tr := openTestTraffic(t)
		dropExchanges(t, tr)
		buf := captureLogs(t)
		f := &mproxy.Flow{Request: &mproxy.Request{Method: "GET", URL: u, Proto: "HTTP/1.1", Header: http.Header{}}}
		(&sink{t: tr}).startStream(f, "websocket")
		assertRedacted(t, buf.String(), "failed to record stream")
		assertStepError(t, buf.String())
	})

	t.Run("external failed", func(t *testing.T) {
		tr := openTestTraffic(t)
		dropExchanges(t, tr)
		buf := captureLogs(t)
		if err := tr.RecordExternal(ExternalExchange{Method: "GET", URL: secretURL, Status: 200}); err == nil {
			t.Fatal("RecordExternal succeeded without an exchanges table")
		}
		assertRedacted(t, buf.String(), "failed to ingest external exchange")
		assertStepError(t, buf.String())
	})
}
