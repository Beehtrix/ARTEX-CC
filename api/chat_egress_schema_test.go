package api

import (
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/audit/schematest"
)

func TestEgressMoveAlertMatchesSchema(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.Options{
		Dir:       dir,
		Resource:  audit.Resource{ServiceVersion: schematest.ServiceVersion, InstanceID: schematest.InstanceID, EngagementID: 7},
		Heartbeat: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })

	alert := EgressMoveAlert(log)
	pinned := []netip.Addr{netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("198.51.100.2")}
	alert(DNSMove{Kind: "root_domain", Value: "example.test", Name: "app.example.test", Pinned: pinned, Addr: netip.MustParseAddr("203.0.113.66")})
	alert(DNSMove{Kind: "domain", Value: "cdn.example.test", Name: "cdn.example.test", Pinned: pinned[:1], Addr: netip.MustParseAddr("203.0.113.67"), Allowed: true})

	lines := schematest.ReadLines(t, filepath.Join(dir, "agent.jsonl"), 2)
	schematest.Check(t, audit.EventAlert+".egress.scope_dns_moved", lines)
}
