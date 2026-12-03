package tools

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/audit/schematest"
)

func TestTamperAlertMatchesSchema(t *testing.T) {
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

	auditTrafficClear(WithIdentity(context.Background(), "chat/7f3a"), log, "*.example.test", 12, 3, nil)
	auditTrafficClear(context.Background(), log, "*", 0, 0, errors.New("database is locked"))
	auditTrafficClear(WithIdentity(context.Background(), "chat/7f3a"), log, "api.example.test", 4, 0, nil)

	lines := schematest.ReadLines(t, filepath.Join(dir, "agent.jsonl"), 3)
	schematest.Check(t, audit.EventAlert+".audit.tamper", lines)
}

// Every traffic_clear is written in full, never folded into a dedup count.
func TestTamperAlertsAreNotDeduplicated(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.Options{Dir: dir, Heartbeat: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	ctx := WithIdentity(context.Background(), "chat/7f3a")
	auditTrafficClear(ctx, log, "*.example.test", 12, 3, nil)
	auditTrafficClear(ctx, log, "api.example.test", 4, 0, nil)

	lines := schematest.ReadLines(t, filepath.Join(dir, "agent.jsonl"), 2)
	for i, want := range []struct {
		host    string
		deleted float64
		count   float64
	}{{"*.example.test", 12, 1}, {"api.example.test", 4, 2}} {
		var rec map[string]any
		if err := json.Unmarshal(lines[i], &rec); err != nil {
			t.Fatal(err)
		}
		if rec["security_rule.name"] != "audit.tamper" || rec["artex.traffic.host"] != want.host || rec["artex.traffic.deleted"] != want.deleted || rec["artex.alert.count"] != want.count {
			t.Errorf("record %d: %v", i+1, rec)
		}
	}
}
