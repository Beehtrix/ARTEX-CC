package traffic

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/egress"
)

func startPacedProxy(t *testing.T) (*http.Client, string) {
	t.Helper()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(target.Close)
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
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("proxy never listened: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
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
