package audit_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/audit/schematest"
)

// A detector's alert, a correlated one and a dedup summary written at close.
func TestDetectionAlertsMatchSchema(t *testing.T) {
	scopeOut := audit.Rule{Name: "scope.out", Description: "Request to a host outside the scope", Category: "scope"}
	bodyLarge := audit.Rule{Name: "body.large", Description: "Large request body to a host outside the scope", Category: "exfil"}
	det := audit.DetectorFunc(func(rec *audit.Record) []audit.Alert {
		if rec.Name != audit.EventHTTP {
			return nil
		}
		host, _ := rec.Attrs["server.address"].(string)
		alerts := []audit.Alert{{Rule: scopeOut, Severity: audit.AlertWarning, Reason: host + " is outside the scope", Attrs: map[string]any{"server.address": host}}}
		if size, _ := rec.Attrs["http.request.body.size"].(int); size > 64<<10 {
			alerts = append(alerts, audit.Alert{Rule: bodyLarge, Severity: audit.AlertWarning, Reason: "large request body to " + host, Attrs: map[string]any{"server.address": host, "http.request.body.size": size}})
		}
		return alerts
	})
	dir := t.TempDir()
	log, err := audit.Open(audit.Options{
		Dir:          dir,
		Resource:     audit.Resource{ServiceVersion: schematest.ServiceVersion, InstanceID: schematest.InstanceID, EngagementID: 7},
		Heartbeat:    time.Hour,
		Detectors:    []audit.Detector{det},
		Correlations: []audit.Correlation{{Name: "exfil.out_of_scope_body", Signals: []string{"scope.out", "body.large"}, Window: 5 * time.Minute, Severity: audit.AlertHigh}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })

	for i, size := range []int{512, 1 << 20} {
		if err := log.Emit(audit.StreamTarget, audit.Event{Name: audit.EventHTTP, Body: "POST https://paste.evil.test/", Attrs: map[string]any{
			"http.request.method":              "POST",
			"http.response.status_code":        200,
			"artex.exchange_id":                []string{"1767225600-0001", "1767225600-0002"}[i],
			"server.address":                   "paste.evil.test",
			"artex.registered_domain":          "evil.test",
			"http.request.body.size":           size,
			"artex.identity":                   "ops/alice",
			"artex.attribution.identity_trust": "claimed",
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	var alerts [][]byte
	var replace []string
	for _, line := range schematest.ReadLines(t, filepath.Join(dir, "target.jsonl"), 5) {
		var rec struct {
			Name string `json:"event_name"`
			UID  string `json:"log.record.uid"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatal(err)
		}
		switch rec.Name {
		case audit.EventAlert:
			alerts = append(alerts, line)
		case audit.EventHTTP:
			replace = append(replace, rec.UID, []string{"01KDX0000000000000000000S1", "01KDX0000000000000000000S2"}[len(replace)/2])
		}
	}
	if len(alerts) != 3 {
		t.Fatalf("%d alerts, want 3", len(alerts))
	}
	schematest.Check(t, audit.EventAlert+".detections", alerts, replace...)
}
