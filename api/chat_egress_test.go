package api

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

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
	if got := egressRules(false, "ARTEX-EXEC", ns, nil, allow); got != want4 {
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
	if got := egressRules(true, "ARTEX-EXEC", ns, nil, allow); got != want6 {
		t.Errorf("IPv6 rules:\n%s\nwant:\n%s", got, want6)
	}
	if got := egressRules(false, "ARTEX-EXEC", nil, nil, nil); strings.Contains(got, " -d ") {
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
	if got := egressRules(false, "ARTEX-EXEC", nil, proxies, nil); got != want4 {
		t.Errorf("IPv4 rules:\n%s\nwant:\n%s", got, want4)
	}
	if got := egressRules(true, "ARTEX-EXEC", nil, proxies, nil); !strings.Contains(got, "-A ARTEX-EXEC -d 2001:db8::80/128 -p tcp --dport 8788 -j ACCEPT\n") || strings.Contains(got, "192.0.2.80") {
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
	rules := egressRules(true, "ARTEX-EXEC", Nameservers([]byte(conf)), nil, nil)
	if !strings.Contains(rules, "-d fe80::1/128 -p udp --dport 53") {
		t.Errorf("zone not stripped:\n%s", rules)
	}
}

// fakeFirewall is a firewall for uids 10001-60000 owned by pid 100 in pid
// namespace 4026531836. Its iptables calls are recorded with stdin's lines
// joined by " | ", and fail when their command and first argument are in
// failing.
type fakeFirewall struct {
	*ExecFirewall
	calls    []string
	failing  map[string]bool
	listing  map[string]string
	live     map[int]bool
	ipv6     bool
	warnings []string
}

func newFakeFirewall() *fakeFirewall {
	ff := &fakeFirewall{ExecFirewall: NewExecFirewall(10001, nil, nil), failing: map[string]bool{}, listing: map[string]string{}, live: map[int]bool{}}
	ff.chain, ff.pid, ff.pidNS = "ARTEX-EXEC-0a1b2c3d", 100, "4026531836"
	ff.run = func(stdin string, args ...string) (string, error) {
		c := strings.Join(args, " ")
		if stdin != "" {
			c += " <" + strings.Join(strings.Split(strings.TrimSuffix(stdin, "\n"), "\n"), " | ")
		}
		ff.calls = append(ff.calls, c)
		if ff.failing[args[0]+" "+args[1]] {
			return "", errors.New("failed")
		}
		if args[1] == "-S" {
			return ff.listing[args[0]], nil
		}
		return "", nil
	}
	ff.alive = func(pid int) bool { return ff.live[pid] }
	ff.ipv6InUse = func() bool { return ff.ipv6 }
	ff.warn = func(msg string, _ ...any) { ff.warnings = append(ff.warnings, msg) }
	return ff
}

func (ff *fakeFirewall) restores(cmd string) []string {
	var out []string
	for _, c := range ff.calls {
		if strings.HasPrefix(c, cmd+" --noflush <") {
			out = append(out, c)
		}
	}
	return out
}

func TestExecFirewall(t *testing.T) {
	ff := newFakeFirewall()
	jump := "-m owner --uid-owner 10001-60000 -m comment --comment artex-cc:pid=100:pidns=4026531836 -j ARTEX-EXEC-0a1b2c3d"
	if err := ff.Install(nil); err != nil {
		t.Fatal(err)
	}
	if got := ff.restores("iptables-restore"); len(got) != 1 || !strings.Contains(got[0], ":ARTEX-EXEC-0a1b2c3d - [0:0]") || !strings.HasSuffix(got[0], " | -I OUTPUT 1 "+jump+" | COMMIT") {
		t.Errorf("IPv4 install did not hook the chain in the same restore:\n%s", strings.Join(ff.calls, "\n"))
	}
	if got := ff.restores("ip6tables-restore"); len(got) != 1 || !strings.Contains(got[0], "icmp6-port-unreachable | -I OUTPUT 1 "+jump) {
		t.Errorf("IPv6 install:\n%s", strings.Join(ff.calls, "\n"))
	}
	if ff.IPv4Only() {
		t.Error("IPv4Only after a full install")
	}

	ff.calls = nil
	if err := ff.Update(nil); err != nil || len(ff.calls) != 0 {
		t.Errorf("unchanged update ran %v, %v", ff.calls, err)
	}
	if err := ff.Update([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}); err != nil || len(ff.calls) != 2 || strings.Contains(strings.Join(ff.calls, ""), "-I OUTPUT") {
		t.Errorf("changed update ran %v, %v", ff.calls, err)
	}

	ff.calls = nil
	ff.Remove()
	want := []string{
		"iptables -D OUTPUT " + jump,
		"iptables -F ARTEX-EXEC-0a1b2c3d",
		"iptables -X ARTEX-EXEC-0a1b2c3d",
		"ip6tables -D OUTPUT " + jump,
		"ip6tables -F ARTEX-EXEC-0a1b2c3d",
		"ip6tables -X ARTEX-EXEC-0a1b2c3d",
	}
	if !slices.Equal(ff.calls, want) {
		t.Errorf("remove:\n%s\nwant:\n%s", strings.Join(ff.calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestExecFirewallRollsBackAFailedIPv6Install(t *testing.T) {
	ff := newFakeFirewall()
	ff.failing["ip6tables-restore --noflush"] = true
	ff.ipv6 = true
	if err := ff.Install(nil); err == nil {
		t.Fatal("a failed IPv6 install with IPv6 configured did not fail")
	}
	if !slices.Contains(ff.calls, "iptables -X ARTEX-EXEC-0a1b2c3d") || slices.Contains(ff.calls, "ip6tables -X ARTEX-EXEC-0a1b2c3d") {
		t.Errorf("rollback:\n%s", strings.Join(ff.calls, "\n"))
	}
}

func TestExecFirewallIPv4OnlyWithoutIPv6(t *testing.T) {
	ff := newFakeFirewall()
	ff.failing["ip6tables-restore --noflush"] = true
	if err := ff.Install(nil); err != nil {
		t.Fatalf("ip6tables unusable without IPv6 failed the install: %v", err)
	}
	if !ff.IPv4Only() || len(ff.warnings) != 1 || !strings.Contains(ff.warnings[0], "IPv4 only") {
		t.Errorf("IPv4Only %v, warnings %q", ff.IPv4Only(), ff.warnings)
	}
	ff.calls = nil
	if err := ff.Update([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}); err != nil || len(ff.calls) != 1 || !strings.HasPrefix(ff.calls[0], "iptables-restore") {
		t.Errorf("update ran %v, %v", ff.calls, err)
	}
	ff.calls = nil
	ff.Remove()
	if len(ff.calls) != 3 || strings.Contains(strings.Join(ff.calls, "\n"), "ip6tables") {
		t.Errorf("remove ran %v", ff.calls)
	}

	ff = newFakeFirewall()
	ff.failing["iptables-restore --noflush"] = true
	if err := ff.Install(nil); err == nil {
		t.Error("a failed IPv4 install succeeded")
	}
}

func TestExecFirewallRemovesStaleChains(t *testing.T) {
	ff := newFakeFirewall()
	ff.live[200] = true
	ff.live[400] = true
	ff.listing["iptables"] = `-P INPUT ACCEPT
-P OUTPUT ACCEPT
-N ARTEX-EXEC
-N ARTEX-EXEC-dead0001
-N ARTEX-EXEC-a11e0002
-N ARTEX-EXEC-0f9a0003
-N ARTEX-EXEC-0de40004
-N ARTEX-EXEC-0dd10005
-N DOCKER
-A OUTPUT -m owner --uid-owner 20001-70000 -m comment --comment "artex-cc:pid=200:pidns=4026531836" -j ARTEX-EXEC-a11e0002
-A OUTPUT -m owner --uid-owner 10001-60000 -m comment --comment "artex-cc:pid=300:pidns=4026531836" -j ARTEX-EXEC-dead0001
-A OUTPUT -m owner --uid-owner 30001-80000 -j ARTEX-EXEC
-A OUTPUT -m owner --uid-owner 70000 -m comment --comment "artex-cc:pid=300:pidns=9999" -j ARTEX-EXEC-0de40004
-A OUTPUT -m owner --uid-owner 90000-99999 -m comment --comment "artex-cc:pid=400:pidns=4026531836" -j ARTEX-EXEC-0dd10005
-A OUTPUT -j DOCKER
-A ARTEX-EXEC-dead0001 -o lo -j ACCEPT
`
	ff.listing["ip6tables"] = ff.listing["iptables"]
	if err := ff.Install(nil); err != nil {
		t.Fatal(err)
	}
	got := ff.restores("iptables-restore")
	var removed []string
	for _, c := range got {
		for l := range strings.SplitSeq(c, " | ") {
			if x, ok := strings.CutPrefix(l, "-X "); ok {
				removed = append(removed, x)
			}
		}
	}
	if want := []string{"ARTEX-EXEC", "ARTEX-EXEC-dead0001", "ARTEX-EXEC-0f9a0003"}; !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v\n%s", removed, want, strings.Join(got, "\n"))
	}
	if !slices.Contains(got, `iptables-restore --noflush <*filter | -D OUTPUT -m owner --uid-owner 10001-60000 -m comment --comment "artex-cc:pid=300:pidns=4026531836" -j ARTEX-EXEC-dead0001 | -F ARTEX-EXEC-dead0001 | -X ARTEX-EXEC-dead0001 | COMMIT`) {
		t.Errorf("the dead serve's chain was not removed with its jump:\n%s", strings.Join(got, "\n"))
	}
	if len(ff.warnings) != 1 || !strings.Contains(ff.warnings[0], "ARTEX_EXEC_UID") {
		t.Errorf("warnings %q, want one about the live overlapping chain", ff.warnings)
	}
}

func TestParseEgressChains(t *testing.T) {
	got := parseEgressChains(`-N ARTEX-EXEC-0000000a
-N ARTEX-EXECUTOR
-N ARTEX-EXEC-custom
-N ARTEX-EXEC-0000000A
-A OUTPUT -m comment --comment "artex-cc:pid=9" -j ARTEX-EXEC-custom
-A OUTPUT -m owner --uid-owner 10001-60000 -m comment --comment artex-cc:pid=7:pidns=12 -j ARTEX-EXEC-0000000a
-A OUTPUT -m owner --uid-owner 5 -m comment --comment "artex-cc:pid=8:pidns=12" -j ARTEX-EXEC-0000000b
`)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if a := got[0]; a.name != "ARTEX-EXEC-0000000a" || a.pid != 7 || a.pidNS != "12" || a.uidFrom != 10001 || a.uidTo != 60000 || len(a.jumps) != 1 {
		t.Errorf("a: %+v", a)
	}
	if b := got[1]; b.name != "ARTEX-EXEC-0000000b" || b.pid != 8 || b.uidFrom != 5 || b.uidTo != 5 {
		t.Errorf("b: %+v", b)
	}
}

func TestIPv6InUse(t *testing.T) {
	loAddr := "00000000000000000000000000000001 01 80 10 80       lo\n"
	loRoute := "00000000000000000000000000000001 80 00000000000000000000000000000000 00 00000000000000000000000000000000 00000000 00000002 00000000 80200001       lo\n"
	ethAddr := "fe800000000000000000000000000001 02 40 20 80     eth0\n"
	ethRoute := "fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001     eth0\n"
	for _, tc := range []struct {
		addrs, routes string
		want          bool
	}{
		{"", "", false},
		{loAddr, loRoute, false},
		{loAddr + ethAddr, loRoute, true},
		{loAddr, loRoute + ethRoute, true},
	} {
		if got := ipv6InUse([]byte(tc.addrs), []byte(tc.routes)); got != tc.want {
			t.Errorf("ipv6InUse(%q, %q) = %v, want %v", tc.addrs, tc.routes, got, tc.want)
		}
	}
}

func TestProxyEgressLookupTimeout(t *testing.T) {
	var deadline time.Time
	_, err := ProxyEgress(context.Background(), "proxy.lan:8788", func(ctx context.Context, _ string) ([]netip.Addr, error) {
		var ok bool
		if deadline, ok = ctx.Deadline(); !ok {
			return nil, errors.New("no deadline")
		}
		return []netip.Addr{netip.MustParseAddr("192.0.2.80")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(deadline); left <= 0 || left > proxyLookupTimeout {
		t.Errorf("lookup deadline %v away, want within %v", left, proxyLookupTimeout)
	}
}
