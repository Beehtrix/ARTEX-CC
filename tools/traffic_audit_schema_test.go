package tools

import (
	"context"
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

	lines := schematest.ReadLines(t, filepath.Join(dir, "agent.jsonl"), 2)
	schematest.Check(t, audit.EventAlert+".audit.tamper", lines)
}
