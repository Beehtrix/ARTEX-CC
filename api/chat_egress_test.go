package api

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func TestResolveEgress(t *testing.T) {
	for in, want := range map[string]string{"": EgressOff, "off": EgressOff, " Proxy ": EgressProxy, "scope": EgressScope} {
		got, err := ResolveEgress(func(string) string { return in })
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ResolveEgress(func(string) string { return "block" }); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func TestEgressUnavailable(t *testing.T) {
	if r := EgressUnavailable(false, true); !strings.Contains(r, "executor uids") {
		t.Errorf("no drop: %q", r)
	}
	if r := EgressUnavailable(true, false); !strings.Contains(r, "--proxy") {
		t.Errorf("no proxy: %q", r)
	}
	if r := EgressUnavailable(true, true); r != "" {
		t.Errorf("available: %q", r)
	}
}

func TestEgressRules(t *testing.T) {
	ns := []netip.Addr{netip.MustParseAddr("127.0.0.11"), netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53")}
	allow := []netip.Prefix{netip.MustParsePrefix("10.10.0.0/24"), netip.MustParsePrefix("2001:db8:1::/64")}
	want4 := `*filter
:ARTEX-EXEC - [0:0]
-A ARTEX-EXEC -o lo -j ACCEPT
-A ARTEX-EXEC -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
-A ARTEX-EXEC -d 192.0.2.53/32 -p udp --dport 53 -j ACCEPT
-A ARTEX-EXEC -d 192.0.2.53/32 -p tcp --dport 53 -j ACCEPT
-A ARTEX-EXEC -d 10.10.0.0/24 -j ACCEPT
-A ARTEX-EXEC -p tcp -j REJECT --reject-with tcp-reset
-A ARTEX-EXEC -j REJECT --reject-with icmp-port-unreachable
COMMIT
`
	if got := egressRules(false, ns, nil, allow); got != want4 {
		t.Errorf("IPv4 rules:\n%s\nwant:\n%s", got, want4)
	}
	want6 := `*filter
:ARTEX-EXEC - [0:0]
-A ARTEX-EXEC -o lo -j ACCEPT
-A ARTEX-EXEC -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
-A ARTEX-EXEC -d 2001:db8::53/128 -p udp --dport 53 -j ACCEPT
-A ARTEX-EXEC -d 2001:db8::53/128 -p tcp --dport 53 -j ACCEPT
-A ARTEX-EXEC -d 2001:db8:1::/64 -j ACCEPT
-A ARTEX-EXEC -p tcp -j REJECT --reject-with tcp-reset
-A ARTEX-EXEC -j REJECT --reject-with icmp6-port-unreachable
COMMIT
`
	if got := egressRules(true, ns, nil, allow); got != want6 {
		t.Errorf("IPv6 rules:\n%s\nwant:\n%s", got, want6)
	}
	if got := egressRules(false, nil, nil, nil); strings.Contains(got, " -d ") {
		t.Errorf("proxy mode without resolvers allows a destination:\n%s", got)
	}
}

func TestEgressRulesProxyBeyondLoopback(t *testing.T) {
	proxies := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.80:8788"), netip.MustParseAddrPort("[2001:db8::80]:8788")}
	want4 := `*filter
:ARTEX-EXEC - [0:0]
-A ARTEX-EXEC -o lo -j ACCEPT
-A ARTEX-EXEC -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
-A ARTEX-EXEC -d 192.0.2.80/32 -p tcp --dport 8788 -j ACCEPT
-A ARTEX-EXEC -p tcp -j REJECT --reject-with tcp-reset
-A ARTEX-EXEC -j REJECT --reject-with icmp-port-unreachable
COMMIT
`
	if got := egressRules(false, nil, proxies, nil); got != want4 {
		t.Errorf("IPv4 rules:\n%s\nwant:\n%s", got, want4)
	}
	if got := egressRules(true, nil, proxies, nil); !strings.Contains(got, "-A ARTEX-EXEC -d 2001:db8::80/128 -p tcp --dport 8788 -j ACCEPT\n") || strings.Contains(got, "192.0.2.80") {
		t.Errorf("IPv6 rules:\n%s", got)
	}
}

func TestProxyEgress(t *testing.T) {
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "proxy.lan":
			return []netip.Addr{netip.MustParseAddr("::ffff:192.0.2.80"), netip.MustParseAddr("127.0.1.1")}, nil
		}
		return nil, errors.New("no such host")
	}
	for listen, want := range map[string][]string{
		"127.0.0.1:8788":      nil,
		"localhost:8788":      nil,
		"[::1]:8788":          nil,
		"0.0.0.0:8788":        nil,
		"[::]:8788":           nil,
		"192.0.2.80:8788":     {"192.0.2.80:8788"},
		"[2001:db8::80]:8788": {"[2001:db8::80]:8788"},
		"proxy.lan:8788":      {"192.0.2.80:8788"},
	} {
		got, err := ProxyEgress(context.Background(), listen, lookup)
		if err != nil {
			t.Errorf("%s: %v", listen, err)
			continue
		}
		var gotS []string
		for _, a := range got {
			gotS = append(gotS, a.String())
		}
		if !slices.Equal(gotS, want) {
			t.Errorf("%s: got %v, want %v", listen, gotS, want)
		}
	}
	if _, err := ProxyEgress(context.Background(), "gone.lan:8788", lookup); err == nil {
		t.Error("an unresolvable proxy host was accepted")
	}
}

func TestScopeEgress(t *testing.T) {
	rules := []tools.ScopeRule{
		{Kind: "ip", Value: "10.0.0.5/32"},
		{Kind: "cidr", Value: "10.0.20.0/24"},
		{Kind: "cidr", Value: "10.0.20.7/24"},
		{Kind: "ip", Value: "::ffff:192.0.2.9/128"},
		{Kind: "root_domain", Value: "example.com"},
		{Kind: "subdomain", Value: "*.lab.example.com"},
		{Kind: "domain", Value: "gone.example"},
		{Kind: "subdomain", Value: "192.0.2.1"},
		{Kind: "refused", Value: "com"},
		{Kind: "company", Value: "Acme"},
	}
	var looked []string
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		looked = append(looked, host)
		switch host {
		case "example.com":
			return []netip.Addr{netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("2001:db8::10")}, nil
		case "lab.example.com":
			return []netip.Addr{netip.MustParseAddr("::ffff:203.0.113.20"), netip.MustParseAddr("0.0.0.0")}, nil
		}
		return nil, errors.New("no such host")
	}
	var got []string
	for _, p := range ScopeEgress(context.Background(), rules, lookup) {
		got = append(got, p.String())
	}
	want := []string{"10.0.0.5/32", "10.0.20.0/24", "192.0.2.1/32", "192.0.2.9/32", "203.0.113.10/32", "203.0.113.20/32", "2001:db8::10/128"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if wantLooked := []string{"example.com", "lab.example.com", "gone.example"}; !slices.Equal(looked, wantLooked) {
		t.Errorf("looked up %v, want %v", looked, wantLooked)
	}
}

func TestNameservers(t *testing.T) {
	conf := "# generated\nsearch lan\nnameserver 127.0.0.11\nnameserver  fe80::1%eth0\nnameserver bogus\noptions ndots:0\n"
	var got []string
	for _, a := range Nameservers([]byte(conf)) {
		got = append(got, a.String())
	}
	if want := []string{"127.0.0.11", "fe80::1%eth0"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	rules := egressRules(true, Nameservers([]byte(conf)), nil, nil)
	if !strings.Contains(rules, "-d fe80::1/128 -p udp --dport 53") {
		t.Errorf("zone not stripped:\n%s", rules)
	}
}

func TestExecFirewall(t *testing.T) {
	var calls []string
	failing := map[string]bool{}
	fw := NewExecFirewall(10001, nil, nil)
	fw.run = func(stdin string, args ...string) error {
		c := strings.Join(args, " ")
		if stdin != "" {
			c += " <" + strings.SplitN(stdin, "\n", 2)[0]
		}
		calls = append(calls, c)
		if failing[args[0]+" "+args[1]] {
			return errors.New("failed")
		}
		return nil
	}
	jump := "-m owner --uid-owner 10001-60000 -j ARTEX-EXEC"
	failing["iptables -C"], failing["ip6tables -C"] = true, true
	if err := fw.Install(nil); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"iptables-restore --noflush <*filter",
		"ip6tables-restore --noflush <*filter",
		"iptables -C OUTPUT " + jump,
		"iptables -I OUTPUT 1 " + jump,
		"ip6tables -C OUTPUT " + jump,
		"ip6tables -I OUTPUT 1 " + jump,
	}
	if !slices.Equal(calls, want) {
		t.Errorf("install:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}

	calls = nil
	if err := fw.Update(nil); err != nil || len(calls) != 0 {
		t.Errorf("unchanged update ran %v, %v", calls, err)
	}
	if err := fw.Update([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}); err != nil || len(calls) != 2 {
		t.Errorf("changed update ran %v, %v", calls, err)
	}

	calls = nil
	failing["ip6tables -I"] = true
	fw2 := NewExecFirewall(10001, nil, nil)
	fw2.run = fw.run
	if err := fw2.Install(nil); err == nil {
		t.Fatal("a failed IPv6 jump did not fail the install")
	}
	if !slices.Contains(calls, "iptables -D OUTPUT "+jump) || !slices.Contains(calls, "iptables -X ARTEX-EXEC") {
		t.Errorf("a failed install left the IPv4 chain in place:\n%s", strings.Join(calls, "\n"))
	}
}
