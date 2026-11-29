package traffic

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/egress"
	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

func startProxy(t *testing.T) *Traffic {
	t.Helper()
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go tr.Start()
	t.Cleanup(func() {
		_ = tr.Shutdown(context.Background())
		tr.Close()
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.Dial("tcp", tr.Addr())
		if err == nil {
			c.Close()
			return tr
		}
		if time.Now().After(deadline) {
			t.Fatalf("proxy never listened: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startPacedProxy(t *testing.T) (*http.Client, string) {
	t.Helper()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(target.Close)
	tr := startProxy(t)
	proxyURL, _ := url.Parse("http://" + tr.Addr())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}, Timeout: 10 * time.Second}
	return client, target.URL
}

func sendThroughProxy(t *testing.T, client *http.Client, target string, n int) time.Duration {
	t.Helper()
	start := time.Now()
	for range n {
		res, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status %d through the proxy", res.StatusCode)
		}
	}
	return time.Since(start)
}

// Requests through the proxy are paced per host by the noise profile, and off
// leaves them alone. Not parallel: the profile is process-wide.
func TestProxyPacesRequestsPerHost(t *testing.T) {
	t.Cleanup(func() { egress.SetProfile(egress.Profile{Name: "off"}) })
	client, target := startPacedProxy(t)
	u, _ := url.Parse(target)

	g := egress.SetProfile(egress.Profile{Name: "test", RPS: 10, Burst: 1, MaxPerHost: 1, MaxGlobal: 4})
	if took := sendThroughProxy(t, client, target, 4); took < 250*time.Millisecond {
		t.Errorf("4 requests at 10/s with a burst of 1 took %v, want about 300ms", took)
	}
	snap := g.Snapshot()
	if len(snap) != 1 || snap[0].Host != egress.HostKey(u) || snap[0].RPM != 4 {
		t.Errorf("noise counters = %+v, want 4 requests to %s", snap, egress.HostKey(u))
	}

	off := egress.SetProfile(egress.Profile{Name: "off"})
	sendThroughProxy(t, client, target, 4)
	if snap := off.Snapshot(); len(snap) != 0 {
		t.Errorf("off counted requests: %+v", snap)
	}
}

// An https target is paced per request inside an intercepted tunnel, and once
// per connection when the tunnel is passed through, where the proxy only sees
// the CONNECT. Both land in the bucket of the target host.
func TestProxyPacesTunnels(t *testing.T) {
	t.Cleanup(func() { egress.SetProfile(egress.Profile{Name: "off"}) })
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(target.Close)
	u, _ := url.Parse(target.URL)
	tr := startProxy(t)
	proxyURL, _ := url.Parse("http://" + tr.Addr())
	client := func(keepAlive bool) *http.Client {
		return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			Proxy:             http.ProxyURL(proxyURL),
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test target and proxy CA
			DisableKeepAlives: !keepAlive,
		}}
	}

	for _, tc := range []struct {
		name        string
		passthrough bool
	}{{"intercepted", false}, {"passthrough", true}} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.passthrough {
				tr.pass.Store(u.Hostname(), time.Now().Add(time.Minute))
				t.Cleanup(func() { tr.pass.Delete(u.Hostname()) })
			}
			g := egress.SetProfile(egress.Profile{Name: "test", RPS: 10, Burst: 1, MaxPerHost: 1, MaxGlobal: 4})
			// Keep-alive on an intercepted tunnel: one CONNECT, four paced
			// requests. Off on a passthrough one: four paced CONNECTs.
			if took := sendThroughProxy(t, client(!tc.passthrough), target.URL, 4); took < 250*time.Millisecond {
				t.Errorf("4 requests at 10/s with a burst of 1 took %v, want about 300ms", took)
			}
			snap := g.Snapshot()
			if len(snap) != 1 || snap[0].Host != egress.HostKey(u) || snap[0].RPM != 4 {
				t.Errorf("noise counters = %+v, want 4 requests to %s", snap, egress.HostKey(u))
			}
		})
	}
}

// A CONNECT to host:443 shares the bucket of https://host, so a host that
// switches between passthrough and interception keeps one budget.
func TestPaceKeyOfConnect(t *testing.T) {
	for _, tc := range []struct{ connect, same string }{
		{"example.com:443", "https://example.com/"},
		{"Example.COM.:443", "https://example.com/"},
		{"example.com:80", "http://example.com/"},
		{"example.com:8443", "https://example.com:8443/"},
		{"[::ffff:10.0.0.1]:443", "https://10.0.0.1/"},
	} {
		r := &mproxy.Request{Method: http.MethodConnect, URL: &url.URL{Host: tc.connect}}
		same, _ := url.Parse(tc.same)
		if got, want := paceKey(r), egress.HostKey(same); got != want {
			t.Errorf("CONNECT %s keys as %q, want %q", tc.connect, got, want)
		}
	}
}
