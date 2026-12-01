package api

import (
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestExecFirewallIPTables installs, updates and removes a real chain, and
// checks that the install removes a dead serve's chain and the shared chain
// of earlier versions. It changes the firewall of the network namespace it
// runs in, so it runs only as root with ARTEX_TEST_IPTABLES=1, as in a
// throwaway container with NET_ADMIN.
func TestExecFirewallIPTables(t *testing.T) {
	if os.Getenv("ARTEX_TEST_IPTABLES") != "1" || os.Geteuid() != 0 {
		t.Skip("set ARTEX_TEST_IPTABLES=1 and run as root in a throwaway network namespace")
	}
	list := func(cmd string) string {
		out, err := runIPTables("", cmd, "-S")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	dead := NewExecFirewall(30001, nil, nil)
	dead.pid = 4194000
	for processAlive(dead.pid) {
		dead.pid++
	}
	if err := dead.Install(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := runIPTables("*filter\n:ARTEX-EXEC - [0:0]\n-A ARTEX-EXEC -j REJECT\n-I OUTPUT 1 -m owner --uid-owner 40001-40010 -j ARTEX-EXEC\nCOMMIT\n", "iptables-restore", "--noflush"); err != nil {
		t.Fatal(err)
	}

	fw := NewExecFirewall(10001, []netip.Addr{netip.MustParseAddr("192.0.2.53")}, nil)
	if err := fw.Install([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fw.Remove)
	v4 := list("iptables")
	t.Logf("after install:\n%s", v4)
	jump := "-A OUTPUT -m owner --uid-owner 10001-60000 -m comment --comment \"artex-cc:pid=" + strconv.Itoa(os.Getpid())
	if !strings.Contains(v4, jump) || !strings.Contains(v4, "-A "+fw.Chain()+" -d 10.0.0.0/24 -j ACCEPT") {
		t.Errorf("own chain missing")
	}
	if strings.Contains(v4, dead.Chain()) || strings.Contains(v4, "-j ARTEX-EXEC\n") || strings.Contains(v4, "-N ARTEX-EXEC\n") {
		t.Errorf("a stale chain survived the install")
	}
	if !fw.IPv4Only() && !strings.Contains(list("ip6tables"), fw.Chain()) {
		t.Errorf("no IPv6 chain")
	}

	if err := fw.Update([]netip.Prefix{netip.MustParsePrefix("10.0.1.0/24")}); err != nil {
		t.Fatal(err)
	}
	v4 = list("iptables")
	if !strings.Contains(v4, "-A "+fw.Chain()+" -d 10.0.1.0/24 -j ACCEPT") || strings.Contains(v4, "10.0.0.0/24") || strings.Count(v4, "-j "+fw.Chain()) != 1 {
		t.Errorf("after update:\n%s", v4)
	}

	fw.Remove()
	if v4, v6 := list("iptables"), list("ip6tables"); strings.Contains(v4+v6, "ARTEX-EXEC") {
		t.Errorf("after remove:\n%s\n%s", v4, v6)
	}
}
