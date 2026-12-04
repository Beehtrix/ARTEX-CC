package traffic

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func selfSignedServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "impostor"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// A request to an Anthropic host whose upstream certificate does not verify,
// self-signed or issued for another name, is never sent: the upstream never
// sees the credential, and nothing reaches the target store.
func TestAnthropicUnverifiedUpstreamRefused(t *testing.T) {
	var reached atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		_, _ = w.Write([]byte(`{"id":"msg_1"}`))
	})
	impostor := selfSignedServer(t, handler)
	trusted := httptest.NewTLSServer(handler)
	t.Cleanup(trusted.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(trusted.URL, "https://"))
	wrongName := "https://localhost:" + port

	for name, base := range map[string]string{"self-signed": impostor.URL, "wrong name": wrongName} {
		t.Run(name, func(t *testing.T) {
			u, _ := url.Parse(base)
			tr, data, log := anthropicSetup(t, u.Host, false)
			res, err := proxyClient(t, tr).Do(anthropicRequest(t, base, false))
			if err == nil {
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				if res.StatusCode != http.StatusBadGateway {
					t.Errorf("status %d %q, want the request refused", res.StatusCode, body)
				}
			}
			closeAudit(t, tr, log)
			if n := reached.Load(); n != 0 {
				t.Fatalf("the unverified upstream got %d requests", n)
			}
			if n, _ := tr.Count(); n != 0 {
				t.Errorf("target store has %d exchanges", n)
			}
			assertNotOnDisk(t, []string{testAPIKey, testOAuthToken}, tr.dir, data)
		})
	}
}

// A target's Connection header is forwarded and recorded as the client sent
// it; only Anthropic requests lose Connection: close upstream, and their
// record still shows it.
func TestConnectionHeaderKeptForTargets(t *testing.T) {
	var got atomic.Value
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(strings.Join(r.Header.Values("Connection"), ","))
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(target.Close)
	tr := startProxy(t)
	req, _ := http.NewRequest(http.MethodGet, target.URL+"/page", nil)
	req.Header.Set("Connection", "close")
	res, err := proxyClient(t, tr).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if v, _ := got.Load().(string); !strings.EqualFold(v, "close") {
		t.Errorf("target got Connection %q, want close", v)
	}
	var id string
	deadline := time.Now().Add(5 * time.Second)
	for id == "" {
		rows, _ := tr.Search("127.0.0.1", 0, 10)
		if len(rows) > 0 {
			id = rows[0].ID
		} else if time.Now().After(deadline) {
			t.Fatal("exchange not recorded")
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	raw, _, err := tr.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(raw), "connection: close") {
		t.Errorf("recorded request lacks Connection: close:\n%s", raw)
	}
}

func TestDropConnectionClose(t *testing.T) {
	for in, want := range map[string]string{"close": "", "Upgrade, close": "Upgrade", "keep-alive": "keep-alive"} {
		h := http.Header{"Connection": {in}}
		orig := dropConnectionClose(h)
		if got := h.Get("Connection"); got != want {
			t.Errorf("%q: Connection %q, want %q", in, got, want)
		}
		if (orig != nil) != strings.Contains(in, "close") {
			t.Errorf("%q: original %v", in, orig)
		}
	}
}

// A chat conversation's Anthropic request, sent with the proxy URL the web
// runner gives claude, goes to the anthropic store with its credentials
// masked and the tag stripped, and never to the target store.
func TestAnthropicThroughRunnerTag(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","content":[{"type":"text","text":"COMPLETION-MARKER"}]}`))
	}))
	t.Cleanup(api.Close)
	apiURL, _ := url.Parse(api.URL)
	tr, data, log := anthropicSetup(t, apiURL.Host, false)
	tr.SetTagKey([]byte("tag-key"))
	tagged, err := tr.TaggedProxyAddr("chat/0b7c6f1e-5d2a-4e8b-9c3f-1a2b3c4d5e6f")
	if err != nil {
		t.Fatal(err)
	}
	proxyURL, _ := url.Parse(tagged)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the proxy's CA
	}}
	res, err := client.Do(anthropicRequest(t, api.URL, false))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	closeAudit(t, tr, log)
	if n, _ := tr.Count(); n != 0 {
		t.Errorf("target store has %d exchanges", n)
	}
	lines := storeLines(t, data)
	if len(lines) != 1 {
		t.Fatalf("anthropic store has %d lines", len(lines))
	}
	h, _ := lines[0]["request_headers"].(map[string]any)
	if fmt.Sprint(h["X-Api-Key"]) != "["+maskedValue+"]" || fmt.Sprint(h["Authorization"]) != "[Bearer "+maskedValue+"]" {
		t.Errorf("stored request headers = %v", h)
	}
	if _, ok := h["Proxy-Authorization"]; ok {
		t.Errorf("the tag was stored: %v", h)
	}
	mac, _ := proxyURL.User.Password()
	assertNotOnDisk(t, []string{testAPIKey, testOAuthToken, mac}, tr.dir, data)
}
