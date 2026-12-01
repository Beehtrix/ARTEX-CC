package api

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"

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

// ScopeEgress is what executors may reach directly in scope mode: every IP
// and CIDR rule, and the addresses each domain rule's own name resolves to.
// Names under a domain rule that are not themselves rules stay reachable
// only through the proxy, since they cannot be listed in advance. A rule
// refused as too broad, or a name that does not resolve, adds nothing.
func ScopeEgress(ctx context.Context, rules []tools.ScopeRule, lookup func(context.Context, string) ([]netip.Addr, error)) []netip.Prefix {
	seen := map[netip.Prefix]bool{}
	var out []netip.Prefix
	add := func(p netip.Prefix) {
		p = p.Masked()
		if !p.IsValid() || p.Addr().IsUnspecified() || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	host := func(a netip.Addr) netip.Prefix {
		a = a.Unmap().WithZone("")
		return netip.PrefixFrom(a, a.BitLen())
	}
	for _, r := range rules {
		v := strings.TrimSpace(r.Value)
		switch r.Kind {
		case "ip", "cidr":
			if p, err := netip.ParsePrefix(v); err == nil {
				if p.Addr().Is4In6() {
					p = netip.PrefixFrom(p.Addr().Unmap(), max(p.Bits()-96, 0))
				}
				add(p)
			} else if a, err := netip.ParseAddr(v); err == nil {
				add(host(a))
			}
		case "root_domain", "subdomain", "domain":
			name := strings.TrimSuffix(strings.TrimPrefix(v, "*."), ".")
			if a, err := netip.ParseAddr(name); err == nil {
				add(host(a))
				continue
			}
			addrs, err := lookup(ctx, name)
			if err != nil {
				continue
			}
			for _, a := range addrs {
				add(host(a))
			}
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return out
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
