package audit_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/audit/schematest"
)

func TestRetentionEventsMatchSchema(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-30 * 24 * time.Hour).UTC()
	rotated := filepath.Join(dir, "target.jsonl."+old.Format("20060102T150405Z"))
	if err := os.WriteFile(rotated, []byte(`{"time":"`+old.Format(time.RFC3339Nano)+`"}`+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(audit.Options{
		Dir:       dir,
		Resource:  audit.Resource{ServiceVersion: schematest.ServiceVersion, InstanceID: schematest.InstanceID, EngagementID: 7},
		Heartbeat: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := audit.Retention{}
	for _, s := range audit.Streams {
		r[s] = audit.StreamRetention{MaxAge: audit.DefaultRetention}
	}
	log.StartRetention(r)
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	lines := schematest.ReadLines(t, filepath.Join(dir, "target.jsonl"), 2)
	var cfg struct {
		Hash string `json:"artex.audit_config.hash"`
	}
	if err := json.Unmarshal(lines[0], &cfg); err != nil {
		t.Fatal(err)
	}
	schematest.Check(t, audit.EventAuditConfig, lines[0:1], cfg.Hash, strings.Repeat("0", 64))
	var pruned struct {
		Bytes      json.Number `json:"artex.audit_pruned.bytes"`
		OldestKept string      `json:"artex.audit_pruned.oldest_kept"`
	}
	if err := json.Unmarshal(lines[1], &pruned); err != nil {
		t.Fatal(err)
	}
	replace := []string{`"artex.audit_pruned.bytes":` + pruned.Bytes.String(), `"artex.audit_pruned.bytes":0`}
	if pruned.OldestKept != "" {
		replace = append(replace, pruned.OldestKept, "2026-01-01T00:00:00.000000000Z")
	}
	schematest.Check(t, audit.EventAuditPruned, lines[1:2], replace...)
}
