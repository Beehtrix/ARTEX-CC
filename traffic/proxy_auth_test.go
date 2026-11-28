package traffic

import (
	"bufio"
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestListenAddrBindsLoopbackForBarePort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in, want string
		loopback bool
	}{
		{":8788", "127.0.0.1:8788", true},
		{"127.0.0.1:8788", "127.0.0.1:8788", true},
		{"[::1]:8788", "[::1]:8788", true},
		{"localhost:8788", "localhost:8788", true},
		{"0.0.0.0:8788", "0.0.0.0:8788", false},
		{"[::]:8788", "[::]:8788", false},
		{"10.0.0.5:8788", "10.0.0.5:8788", false},
		{"proxy.example:8788", "proxy.example:8788", false},
		{"8788", "8788", false},
	} {
		if got := ListenAddr(tc.in); got != tc.want {
			t.Errorf("ListenAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := LoopbackOnly(tc.in); got != tc.loopback {
			t.Errorf("LoopbackOnly(%q) = %v, want %v", tc.in, got, tc.loopback)
		}
	}
}

func TestOpenBarePortListensOnLoopback(t *testing.T) {
	t.Parallel()
	tr, err := Open(t.TempDir(), ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	if host, _, _ := net.SplitHostPort(tr.Addr()); host != "127.0.0.1" {
		t.Errorf("Addr() = %q, want a 127.0.0.1 listener", tr.Addr())
	}
}

func TestProxyAddrCredentials(t *testing.T) {
	t.Parallel()
	tr := &Traffic{addr: "10.0.0.5:8788"}
	tr.SetProxyAuth("artex", "s3cret")
	if got := tr.ProxyAddr(); got != "http://artex:s3cret@10.0.0.5:8788" {
		t.Errorf("ProxyAddr = %q, want credentials for a non-loopback listener", got)
	}
	all := &Traffic{addr: "0.0.0.0:8788"}
	all.SetProxyAuth("artex", "s3cret")
	if got := all.ProxyAddr(); got != "http://127.0.0.1:8788" {
		t.Errorf("ProxyAddr = %q, want loopback without credentials", got)
	}
}

func TestAuthorizeClient(t *testing.T) {
	t.Parallel()
	basic := func(userpass string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(userpass))
	}
	req := func(remote, auth string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, "http://target.example/", nil)
		r.RemoteAddr = remote
		if auth != "" {
			r.Header.Set("Proxy-Authorization", auth)
		}
		return r
	}

	unset := &Traffic{}
	if ok, _ := unset.authorizeClient(nil, req("192.0.2.7:5555", basic("artex:s3cret"))); ok {
		t.Error("non-loopback client admitted with no credentials configured")
	}

	tr := &Traffic{}
	tr.SetProxyAuth("artex", "s3cret")
	for _, tc := range []struct {
		remote, auth string
		want         bool
	}{
		{"127.0.0.1:5555", "", true},
		{"[::1]:5555", "", true},
		{"192.0.2.7:5555", "", false},
		{"192.0.2.7:5555", basic("artex:wrong"), false},
		{"192.0.2.7:5555", basic("other:s3cret"), false},
		{"192.0.2.7:5555", "Bearer s3cret", false},
		{"192.0.2.7:5555", basic("artex:s3cret"), true},
	} {
		r := req(tc.remote, tc.auth)
		ok, _ := tr.authorizeClient(nil, r)
		if ok != tc.want {
			t.Errorf("%s with %q: admitted = %v, want %v", tc.remote, tc.auth, ok, tc.want)
		}
		if ok && r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("%s: Proxy-Authorization left on an admitted request", tc.remote)
		}
	}
}

// nonLoopbackIP returns an address of this host that is not loopback, so a
// client dialing it is seen as remote.
func nonLoopbackIP(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			return n.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 address")
	return ""
}

func TestProxyRequires407ForRemoteClients(t *testing.T) {
	t.Parallel()
	ip := nonLoopbackIP(t)
	tr, err := Open(t.TempDir(), "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	tr.SetProxyAuth("artex", "s3cret")
	go tr.Start()
	t.Cleanup(func() { tr.Shutdown(context.Background()) })
	_, port, _ := net.SplitHostPort(tr.Addr())

	connect := func(host, auth string) int {
		var c net.Conn
		deadline := time.Now().Add(5 * time.Second)
		for {
			c, err = net.Dial("tcp", net.JoinHostPort(host, port))
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("dial %s: %v", host, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		defer c.Close()
		req := "CONNECT unreachable.invalid:443 HTTP/1.1\r\nHost: unreachable.invalid:443\r\n"
		if auth != "" {
			req += "Proxy-Authorization: " + auth + "\r\n"
		}
		if _, err := c.Write([]byte(req + "\r\n")); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatalf("read CONNECT response via %s: %v", host, err)
		}
		return res.StatusCode
	}

	if got := connect(ip, ""); got != http.StatusProxyAuthRequired {
		t.Errorf("remote CONNECT without credentials: %d, want 407", got)
	}
	good := "Basic " + base64.StdEncoding.EncodeToString([]byte("artex:s3cret"))
	if got := connect(ip, good); got == http.StatusProxyAuthRequired {
		t.Error("remote CONNECT with credentials got 407")
	}
	if got := connect("127.0.0.1", ""); got == http.StatusProxyAuthRequired {
		t.Error("loopback CONNECT got 407")
	}
	u, _ := url.Parse(tr.ProxyAddr())
	if u.User != nil || !strings.HasPrefix(u.Host, "127.0.0.1:") {
		t.Errorf("ProxyAddr = %q, want loopback without credentials", tr.ProxyAddr())
	}
}
