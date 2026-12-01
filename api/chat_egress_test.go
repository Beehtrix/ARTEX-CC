package api

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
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
	for _, p := range NewScopeEgress(true, nil).Allow(context.Background(), rules, lookup) {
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

func TestResolveEgressPin(t *testing.T) {
	for in, want := range map[string]bool{"": true, "on": true, " OFF ": false} {
		got, err := ResolveEgressPin(func(string) string { return in })
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ResolveEgressPin(func(string) string { return "maybe" }); err == nil {
		t.Error("an unknown value was accepted")
	}
}

func TestPinDomains(t *testing.T) {
	type step struct {
		resolved map[string][]string
		allow    []string
		moved    []string
	}
	ipScope := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24"), netip.MustParsePrefix("2001:db8:a::/48")}
	for _, tc := range []struct {
		name  string
		pin   bool
		steps []step
	}{
		{"first resolution pins whatever it returns", true, []step{
			{map[string][]string{"a.test": {"198.51.100.1", "10.0.0.9"}}, []string{"10.0.0.0/24", "10.0.0.9/32", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
		}},
		{"unchanged", true, []step{
			{map[string][]string{"a.test": {"198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
		}},
		{"moved outside IP scope stays on the proxy and alerts once", true, []step{
			{map[string][]string{"a.test": {"198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"203.0.113.66"}}, []string{"10.0.0.0/24", "2001:db8:a::/48"}, []string{"203.0.113.66"}},
			{map[string][]string{"a.test": {"203.0.113.66", "198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
		}},
		{"moved inside IP scope", true, []step{
			{map[string][]string{"a.test": {"198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"10.0.0.20"}}, []string{"10.0.0.0/24", "10.0.0.20/32", "2001:db8:a::/48"}, nil},
		}},
		{"a failed lookup keeps the pin", true, []step{
			{map[string][]string{"a.test": {"198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": nil}, []string{"10.0.0.0/24", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"203.0.113.66"}}, []string{"10.0.0.0/24", "2001:db8:a::/48"}, []string{"203.0.113.66"}},
		}},
		{"rule removed and added again pins afresh", true, []step{
			{map[string][]string{"a.test": {"198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"203.0.113.66"}}, []string{"10.0.0.0/24", "2001:db8:a::/48"}, []string{"203.0.113.66"}},
			{map[string][]string{}, []string{"10.0.0.0/24", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"203.0.113.66"}}, []string{"10.0.0.0/24", "203.0.113.66/32", "2001:db8:a::/48"}, nil},
		}},
		{"IPv6", true, []step{
			{map[string][]string{"a.test": {"2001:db8:1::1"}}, []string{"10.0.0.0/24", "2001:db8:1::1/128", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"2001:db8:1::1", "2001:db8:66::1", "2001:db8:a::5"}}, []string{"10.0.0.0/24", "2001:db8:1::1/128", "2001:db8:a::/48", "2001:db8:a::5/128"}, []string{"2001:db8:66::1"}},
		}},
		{"pinning off allows the move but still alerts", false, []step{
			{map[string][]string{"a.test": {"198.51.100.1"}}, []string{"10.0.0.0/24", "198.51.100.1/32", "2001:db8:a::/48"}, nil},
			{map[string][]string{"a.test": {"203.0.113.66"}}, []string{"10.0.0.0/24", "203.0.113.66/32", "2001:db8:a::/48"}, []string{"203.0.113.66"}},
			{map[string][]string{"a.test": {"203.0.113.66"}}, []string{"10.0.0.0/24", "203.0.113.66/32", "2001:db8:a::/48"}, nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pins map[string]domainPin
			for i, st := range tc.steps {
				var domains []domainResolution
				for name, addrs := range st.resolved {
					d := domainResolution{kind: "domain", value: name, name: name}
					for _, a := range addrs {
						d.addrs = append(d.addrs, netip.MustParseAddr(a))
					}
					domains = append(domains, d)
				}
				allow, next, moved := pinDomains(pins, ipScope, domains, tc.pin)
				pins = next
				var gotAllow, gotMoved []string
				for _, p := range allow {
					gotAllow = append(gotAllow, p.String())
				}
				for _, m := range moved {
					gotMoved = append(gotMoved, m.Addr.String())
					if m.Allowed == tc.pin || m.Name != "a.test" || len(m.Pinned) == 0 {
						t.Errorf("step %d: move %+v", i, m)
					}
				}
				if !slices.Equal(gotAllow, st.allow) {
					t.Errorf("step %d: allow %v, want %v", i, gotAllow, st.allow)
				}
				if !slices.Equal(gotMoved, st.moved) {
					t.Errorf("step %d: moved %v, want %v", i, gotMoved, st.moved)
				}
			}
		})
	}
}

type fakeAuditor struct {
	streams []audit.Stream
	events  []audit.Event
}

func (f *fakeAuditor) Emit(stream audit.Stream, ev audit.Event) error {
	f.streams = append(f.streams, stream)
	f.events = append(f.events, ev)
	return nil
}

func TestScopeEgressAlertsOnMove(t *testing.T) {
	addr := "198.51.100.1"
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
	rules := []tools.ScopeRule{{Kind: "root_domain", Value: "target.test"}}
	fa := &fakeAuditor{}
	s := NewScopeEgress(true, EgressMoveAlert(fa))
	s.Allow(context.Background(), rules, lookup)
	addr = "203.0.113.66"
	for range 3 {
		if got := s.Allow(context.Background(), rules, lookup); len(got) != 0 {
			t.Fatalf("moved address allowed: %v", got)
		}
	}
	if len(fa.events) != 1 {
		t.Fatalf("got %d alerts, want 1", len(fa.events))
	}
	ev := fa.events[0]
	if fa.streams[0] != audit.StreamAgent || ev.Name != "artex.alert" || ev.Severity != audit.SeverityWarn {
		t.Errorf("stream %q, event %q, severity %d", fa.streams[0], ev.Name, ev.Severity)
	}
	for k, want := range map[string]any{
		"security_rule.name":   "egress.scope_dns_moved",
		"artex.alert.severity": "warning",
		"artex.scope_rule":     "target.test",
		"server.address":       "target.test",
		"artex.egress.address": "203.0.113.66",
		"artex.egress.action":  "proxy_only",
	} {
		if ev.Attrs[k] != want {
			t.Errorf("%s = %v, want %v", k, ev.Attrs[k], want)
		}
	}
	if got, _ := ev.Attrs["artex.egress.pinned_addresses"].([]string); !slices.Equal(got, []string{"198.51.100.1"}) {
		t.Errorf("pinned addresses %v", ev.Attrs["artex.egress.pinned_addresses"])
	}
	if !strings.Contains(ev.Body, "recording proxy") {
		t.Errorf("body %q", ev.Body)
	}
}

func TestScopeEgressPinsByName(t *testing.T) {
	addr := "198.51.100.1"
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
	fa := &fakeAuditor{}
	s := NewScopeEgress(true, EgressMoveAlert(fa))
	s.Allow(context.Background(), []tools.ScopeRule{{Kind: "domain", Value: "a.test"}}, lookup)
	addr = "203.0.113.66"
	rules := []tools.ScopeRule{{Kind: "domain", Value: "a.test"}, {Kind: "root_domain", Value: "*.A.test."}}
	for range 2 {
		if got := s.Allow(context.Background(), rules, lookup); len(got) != 0 {
			t.Fatalf("a rule added after the move allowed it: %v", got)
		}
	}
	if len(fa.events) != 1 {
		t.Errorf("got %d alerts, want 1", len(fa.events))
	}
}

func TestScopeEgressBoundsMoveReports(t *testing.T) {
	n := 0
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		n++
		return []netip.Addr{netip.AddrFrom4([4]byte{203, 0, byte(n >> 8), byte(n)})}, nil
	}
	var moves int
	s := NewScopeEgress(true, func(DNSMove) { moves++ })
	rules := []tools.ScopeRule{{Kind: "domain", Value: "a.test"}}
	for range maxDNSMoveReports * 3 {
		s.Allow(context.Background(), rules, lookup)
	}
	if moves != maxDNSMoveReports || len(s.pins["a.test"].reported) != maxDNSMoveReports {
		t.Errorf("got %d moves and %d reported, want %d", moves, len(s.pins["a.test"].reported), maxDNSMoveReports)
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
