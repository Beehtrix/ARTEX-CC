package tools

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/traffic"
)

// The traffic_* tools never see an Anthropic exchange, and traffic_clear
// leaves the anthropic store alone.
func TestTrafficToolsExcludeAnthropicStream(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","model":"claude-test","usage":{"input_tokens":1,"output_tokens":2}}`))
	}))
	t.Cleanup(api.Close)
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("target page"))
	}))
	t.Cleanup(target.Close)
	apiURL, _ := url.Parse(api.URL)

	data := t.TempDir()
	tr, err := traffic.Open(filepath.Join(data, "traffic"), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(data, "traffic-anthropic")
	roots := x509.NewCertPool()
	roots.AddCert(api.Certificate())
	if err := tr.SetAnthropic(traffic.AnthropicConfig{Hosts: []string{apiURL.Host}, Dir: store, Roots: roots}); err != nil {
		t.Fatal(err)
	}
	go tr.Start()
	t.Cleanup(func() {
		_ = tr.Shutdown(context.Background())
		tr.Close()
	})
	waitListening(t, tr.Addr())

	proxyURL, _ := url.Parse("http://" + tr.Addr())
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test servers and proxy CA
	}}
	for _, u := range []string{api.URL + "/v1/messages", target.URL + "/v1/messages"} {
		req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(`{"model":"claude-test","messages":[]}`))
		req.Header.Set("X-Api-Key", "sk-ant-api03-toolsTestKey")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}

	reg := NewRegistry()
	RegisterTrafficTools(reg, tr, &clearMockStore{}, 1, 1, &recordingAuditor{})
	run := func(name, in string) string {
		t.Helper()
		tool, _ := reg.Lookup(name)
		r, err := tool.Run(context.Background(), json.RawMessage(in))
		if err != nil || r.IsError {
			t.Fatalf("%s = %v, %v", name, r.Content, err)
		}
		return r.Content
	}

	if got := run("traffic_search", `{"host":"`+apiURL.Host+`"}`); !strings.Contains(got, `"count":0`) {
		t.Errorf("traffic_search for the anthropic host = %s", got)
	}
	if got := run("traffic_search", `{"host":"127.0.0.1","query":"v1/messages","limit":10}`); !strings.Contains(got, `"count":1`) || strings.Contains(got, apiURL.Host) {
		t.Errorf("traffic_search = %s, want the target exchange only", got)
	}
	if got := run("traffic_hosts", `{}`); strings.Contains(got, apiURL.Port()) {
		t.Errorf("traffic_hosts lists the anthropic host: %s", got)
	}

	before := anthropicStoreSize(t, store)
	if before == 0 {
		t.Fatal("anthropic store is empty")
	}
	for _, host := range []string{apiURL.Host, "127.0.0.1", "."} {
		run("traffic_clear", `{"host":"`+host+`"}`)
	}
	if after := anthropicStoreSize(t, store); after != before {
		t.Errorf("traffic_clear changed the anthropic store: %d bytes, was %d", after, before)
	}
}

func anthropicStoreSize(t *testing.T, dir string) int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		n += info.Size()
	}
	return n
}

func waitListening(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("proxy never listened: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
