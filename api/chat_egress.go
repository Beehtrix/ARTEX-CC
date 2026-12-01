package api

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

// Values of ARTEX_EXEC_EGRESS.
const (
	EgressOff   = "off"
	EgressProxy = "proxy"
	EgressScope = "scope"
)

const egressChain = "ARTEX-EXEC"

// ResolveEgress reads ARTEX_EXEC_EGRESS.
func ResolveEgress(getenv func(string) string) (string, error) {
	switch mode := strings.ToLower(strings.TrimSpace(getenv("ARTEX_EXEC_EGRESS"))); mode {
	case "", EgressOff:
		return EgressOff, nil
	case EgressProxy, EgressScope:
		return mode, nil
	default:
		return "", fmt.Errorf("ARTEX_EXEC_EGRESS=%q must be off, proxy or scope", mode)
	}
}

// EgressUnavailable is why the executor firewall cannot apply, or empty.
// It tells executors apart from the server only by uid, so it needs the
// privilege drop, and it leaves them the recording proxy as their way out,
// so it needs the proxy.
func EgressUnavailable(drop, proxy bool) string {
	switch {
	case !drop:
		return "commands do not run as executor uids (needs serve as root on Linux)"
	case !proxy:
		return "the recording proxy is off (needs --proxy)"
	}
	return ""
}

// ExecFirewall restricts what the executor uids, every conversation's and
// the base id capture_command_output runs as, may send: an OUTPUT jump on
// the whole uid range into a chain that accepts loopback, where the
// recording proxy and the hook endpoint listen, replies, DNS to the
// system's resolvers, the proxy's own address when it listens beyond
// loopback, and the allowed prefixes, and rejects the rest.
type ExecFirewall struct {
	uidFrom, uidTo int
	nameservers    []netip.Addr
	proxies        []netip.AddrPort
	run            func(stdin string, args ...string) error
	applied        string
}

func NewExecFirewall(baseUID int, nameservers []netip.Addr, proxies []netip.AddrPort) *ExecFirewall {
	return &ExecFirewall{
		uidFrom:     baseUID,
		uidTo:       baseUID + execIDRange - 1,
		nameservers: nameservers,
		proxies:     proxies,
		run:         runIPTables,
	}
}

var egressFamilies = []struct {
	v6       bool
	iptables string
}{{false, "iptables"}, {true, "ip6tables"}}

// Install loads the chain with allow and hooks it into OUTPUT, for IPv4 and
// IPv6. On failure it removes what it installed.
func (f *ExecFirewall) Install(allow []netip.Prefix) error {
	if err := f.Update(allow); err != nil {
		f.Remove()
		return err
	}
	jump := f.jumpArgs()
	for _, fam := range egressFamilies {
		if f.run("", append([]string{fam.iptables, "-C", "OUTPUT"}, jump...)...) == nil {
			continue
		}
		if err := f.run("", append([]string{fam.iptables, "-I", "OUTPUT", "1"}, jump...)...); err != nil {
			f.Remove()
			return err
		}
	}
	return nil
}

// Update replaces the chain's rules, atomically per family, when allow
// changed them.
func (f *ExecFirewall) Update(allow []netip.Prefix) error {
	var all string
	rules := make([]string, len(egressFamilies))
	for i, fam := range egressFamilies {
		rules[i] = egressRules(fam.v6, f.nameservers, f.proxies, allow)
		all += rules[i]
	}
	if all == f.applied {
		return nil
	}
	for i, fam := range egressFamilies {
		if err := f.run(rules[i], fam.iptables+"-restore", "--noflush"); err != nil {
			f.applied = ""
			return err
		}
	}
	f.applied = all
	return nil
}

// Remove unhooks and deletes the chain. It is best effort: a family that
// never got the chain fails each step.
func (f *ExecFirewall) Remove() {
	jump := f.jumpArgs()
	for _, fam := range egressFamilies {
		_ = f.run("", append([]string{fam.iptables, "-D", "OUTPUT"}, jump...)...)
		_ = f.run("", fam.iptables, "-F", egressChain)
		_ = f.run("", fam.iptables, "-X", egressChain)
	}
	f.applied = ""
}

func (f *ExecFirewall) jumpArgs() []string {
	return []string{"-m", "owner", "--uid-owner", f.UIDRange(), "-j", egressChain}
}

// UIDRange is the uids the firewall applies to, as iptables writes it.
func (f *ExecFirewall) UIDRange() string {
	return strconv.Itoa(f.uidFrom) + "-" + strconv.Itoa(f.uidTo)
}

// egressRules is the iptables-restore input that replaces the chain's rules
// for one address family, leaving the rest of the filter table alone.
func egressRules(v6 bool, nameservers []netip.Addr, proxies []netip.AddrPort, allow []netip.Prefix) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*filter\n:%s - [0:0]\n", egressChain)
	rule := func(format string, a ...any) {
		fmt.Fprintf(&b, "-A %s "+format+"\n", append([]any{egressChain}, a...)...)
	}
	rule("-o lo -j ACCEPT")
	rule("-m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT")
	for _, ns := range nameservers {
		ns = ns.Unmap().WithZone("")
		if ns.Is6() != v6 || ns.IsLoopback() {
			continue
		}
		for _, proto := range []string{"udp", "tcp"} {
			rule("-d %s -p %s --dport 53 -j ACCEPT", netip.PrefixFrom(ns, ns.BitLen()), proto)
		}
	}
	for _, p := range proxies {
		if p.Addr().Is6() == v6 {
			rule("-d %s -p tcp --dport %d -j ACCEPT", netip.PrefixFrom(p.Addr(), p.Addr().BitLen()), p.Port())
		}
	}
	for _, p := range allow {
		if p.Addr().Is6() == v6 {
			rule("-d %s -j ACCEPT", p)
		}
	}
	rule("-p tcp -j REJECT --reject-with tcp-reset")
	if v6 {
		rule("-j REJECT --reject-with icmp6-port-unreachable")
	} else {
		rule("-j REJECT --reject-with icmp-port-unreachable")
	}
	b.WriteString("COMMIT\n")
	return b.String()
}

// ResolveEgressPin reads ARTEX_EXEC_EGRESS_PIN: whether scope mode holds a
// domain rule to the addresses it first resolved to.
func ResolveEgressPin(getenv func(string) string) (bool, error) {
	switch v := strings.ToLower(strings.TrimSpace(getenv("ARTEX_EXEC_EGRESS_PIN"))); v {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, fmt.Errorf("ARTEX_EXEC_EGRESS_PIN=%q must be on or off", v)
	}
}

// ScopeEgress is what executors may reach directly in scope mode: every IP
// and CIDR rule, and the addresses each domain rule's own name resolves to.
// Names under a domain rule that are not themselves rules stay reachable
// only through the proxy, since they cannot be listed in advance. A rule
// refused as too broad, or a name that does not resolve, adds nothing.
//
// Whoever runs a name's DNS, often the target, can point it anywhere, so a
// domain rule's name is pinned to the addresses its first successful
// resolution returned, shared by every rule naming it. A later address
// outside the pin and the IP rules is reported once to alert and, while
// pinning is on, left to the proxy. Pins live in memory: removing the last
// rule naming a name drops its pin, and a restart pins every rule afresh. It is not safe for concurrent use.
type ScopeEgress struct {
	pin   bool
	alert func(DNSMove)
	pins  map[string]domainPin
}

func NewScopeEgress(pin bool, alert func(DNSMove)) *ScopeEgress {
	return &ScopeEgress{pin: pin, alert: alert}
}

// Allow resolves rules and returns the prefixes executors may reach directly.
func (s *ScopeEgress) Allow(ctx context.Context, rules []tools.ScopeRule, lookup func(context.Context, string) ([]netip.Addr, error)) []netip.Prefix {
	ipScope, domains := scopeTargets(ctx, rules, lookup)
	allow, pins, moved := pinDomains(s.pins, ipScope, domains, s.pin)
	s.pins = pins
	if s.alert != nil {
		for _, m := range moved {
			s.alert(m)
		}
	}
	return allow
}

// DNSMove is an address a pinned domain rule's name newly resolved to,
// outside its pin and the IP rules. Allowed says whether it was allowed
// directly anyway, with pinning off.
type DNSMove struct {
	Kind, Value, Name string
	Pinned            []netip.Addr
	Addr              netip.Addr
	Allowed           bool
}

type domainPin struct {
	addrs    []netip.Addr
	reported map[netip.Addr]bool
}

type domainResolution struct {
	kind, value, name string
	addrs             []netip.Addr
}

func hostPrefix(a netip.Addr) netip.Prefix {
	a = a.Unmap().WithZone("")
	return netip.PrefixFrom(a, a.BitLen())
}

// scopeTargets splits rules into the prefixes of IP and CIDR rules, and of
// domain rules naming an address, and what each other domain rule's name
// resolved to, no addresses when the lookup failed.
func scopeTargets(ctx context.Context, rules []tools.ScopeRule, lookup func(context.Context, string) ([]netip.Addr, error)) ([]netip.Prefix, []domainResolution) {
	var ipScope []netip.Prefix
	var domains []domainResolution
	seen := map[string]bool{}
	for _, r := range rules {
		v := strings.TrimSpace(r.Value)
		switch r.Kind {
		case "ip", "cidr":
			if p, err := netip.ParsePrefix(v); err == nil {
				if p.Addr().Is4In6() {
					p = netip.PrefixFrom(p.Addr().Unmap(), max(p.Bits()-96, 0))
				}
				ipScope = append(ipScope, p)
			} else if a, err := netip.ParseAddr(v); err == nil {
				ipScope = append(ipScope, hostPrefix(a))
			}
		case "root_domain", "subdomain", "domain":
			name := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(v, "*."), "."))
			if a, err := netip.ParseAddr(name); err == nil {
				ipScope = append(ipScope, hostPrefix(a))
				continue
			}
			d := domainResolution{kind: r.Kind, value: v, name: name}
			if seen[name] {
				continue
			}
			seen[name] = true
			if addrs, err := lookup(ctx, name); err == nil {
				for _, a := range addrs {
					if a = a.Unmap().WithZone(""); a.IsValid() && !a.IsUnspecified() {
						d.addrs = append(d.addrs, a)
					}
				}
			}
			domains = append(domains, d)
		}
	}
	return ipScope, domains
}

// maxDNSMoveReports bounds the alerts, and the memory, one name whose DNS
// returns fresh addresses on every refresh can cause.
const maxDNSMoveReports = 32

// pinDomains decides what executors may reach directly from the IP rules'
// prefixes and this refresh's domain resolutions, and returns the pins to
// keep and the addresses to report. A name's first resolution with
// addresses becomes its pin, a failed lookup keeps it, and a name no longer
// listed loses it. An address in neither the pin nor ipScope is reported
// once, up to maxDNSMoveReports per pin, and allowed only when pin is false.
func pinDomains(pins map[string]domainPin, ipScope []netip.Prefix, domains []domainResolution, pin bool) ([]netip.Prefix, map[string]domainPin, []DNSMove) {
	seen := map[netip.Prefix]bool{}
	var allow []netip.Prefix
	add := func(p netip.Prefix) {
		p = p.Masked()
		if !p.IsValid() || p.Addr().IsUnspecified() || seen[p] {
			return
		}
		seen[p] = true
		allow = append(allow, p)
	}
	for _, p := range ipScope {
		add(p)
	}
	inIPScope := func(a netip.Addr) bool {
		return slices.ContainsFunc(ipScope, func(p netip.Prefix) bool { return p.Contains(a) })
	}
	next := map[string]domainPin{}
	var moved []DNSMove
	for _, d := range domains {
		old, pinned := pins[d.name]
		if !pinned {
			for _, a := range d.addrs {
				add(hostPrefix(a))
			}
			if len(d.addrs) > 0 {
				addrs := slices.Clone(d.addrs)
				slices.SortFunc(addrs, netip.Addr.Compare)
				next[d.name] = domainPin{addrs: slices.Compact(addrs)}
			}
			continue
		}
		cur := domainPin{addrs: old.addrs, reported: maps.Clone(old.reported)}
		for _, a := range d.addrs {
			switch {
			case slices.Contains(old.addrs, a), inIPScope(a):
				add(hostPrefix(a))
				continue
			case !pin:
				add(hostPrefix(a))
			}
			if cur.reported[a] || len(cur.reported) >= maxDNSMoveReports {
				continue
			}
			if cur.reported == nil {
				cur.reported = map[netip.Addr]bool{}
			}
			cur.reported[a] = true
			moved = append(moved, DNSMove{Kind: d.kind, Value: d.value, Name: d.name, Pinned: old.addrs, Addr: a, Allowed: !pin})
		}
		next[d.name] = cur
	}
	slices.SortFunc(allow, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return allow, next, moved
}

// EgressMoveAlert reports a DNSMove as an egress.scope_dns_moved alert on
// the agent audit stream, and logs it.
func EgressMoveAlert(auditor tools.AuditEmitter) func(DNSMove) {
	return func(m DNSMove) {
		pinned := make([]string, len(m.Pinned))
		for i, a := range m.Pinned {
			pinned[i] = a.String()
		}
		action := "proxy_only"
		if m.Allowed {
			action = "allowed"
		}
		slog.Warn("an in-scope domain resolved outside its pinned addresses and the IP scope", "rule", m.Value, "name", m.Name, "address", m.Addr, "pinned", pinned, "action", action)
		if auditor == nil {
			return
		}
		body := fmt.Sprintf("in-scope %s now resolves to %s, outside its pinned addresses %s and the IP scope", m.Name, m.Addr, strings.Join(pinned, ", "))
		if m.Allowed {
			body += "; allowed directly since ARTEX_EXEC_EGRESS_PIN=off"
		} else {
			body += "; reachable only through the recording proxy"
		}
		ev := audit.Event{Time: time.Now(), Severity: audit.SeverityWarn, Name: "artex.alert", Body: body, Attrs: map[string]any{
			"security_rule.name":            "egress.scope_dns_moved",
			"security_rule.description":     "In-scope domain resolved outside its pinned addresses and the IP scope",
			"security_rule.category":        "scope",
			"artex.alert.severity":          "warning",
			"artex.scope_rule_kind":         m.Kind,
			"artex.scope_rule":              m.Value,
			"server.address":                m.Name,
			"artex.egress.address":          m.Addr.String(),
			"artex.egress.pinned_addresses": pinned,
			"artex.egress.action":           action,
		}}
		if err := auditor.Emit(audit.StreamAgent, ev); err != nil {
			slog.Warn("could not record an egress DNS move in the audit log", "name", m.Name, "err", err)
		}
	}
}

// ProxyEgress is where executors reach the recording proxy listening on
// listen, a host and port, beyond loopback: the addresses its host names.
// A listener on loopback or on every interface is reached through loopback,
// which the chain allows anyway, so it adds nothing.
func ProxyEgress(ctx context.Context, listen string, lookup func(context.Context, string) ([]netip.Addr, error)) ([]netip.AddrPort, error) {
	host, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("proxy port %q: %w", portStr, err)
	}
	if host == "" || host == "localhost" {
		return nil, nil
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = append(addrs, a)
	} else if addrs, err = lookup(ctx, host); err != nil {
		return nil, fmt.Errorf("resolving the proxy address %q: %w", host, err)
	}
	var out []netip.AddrPort
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		if a.IsLoopback() || a.IsUnspecified() {
			continue
		}
		out = append(out, netip.AddrPortFrom(a, uint16(port)))
	}
	return out, nil
}

// Nameservers lists the nameserver addresses in resolv.conf content.
func Nameservers(resolvConf []byte) []netip.Addr {
	var out []netip.Addr
	for line := range strings.SplitSeq(string(resolvConf), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		if a, err := netip.ParseAddr(f[1]); err == nil {
			out = append(out, a)
		}
	}
	return out
}

func runIPTables(stdin string, args ...string) error {
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // fixed iptables binaries with generated rules
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}
