package audit_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/audit"
	"github.com/SREsAreHumanToo/ARTEX-CC/audit/schematest"
)

func TestHeartbeatMatchesSchema(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.Options{
		Dir:       dir,
		Resource:  audit.Resource{ServiceVersion: schematest.ServiceVersion, InstanceID: schematest.InstanceID, EngagementID: 7},
		Heartbeat: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if err := log.Emit(audit.StreamAgent, audit.Event{Name: audit.EventToolCall, Body: "ping ok", Attrs: map[string]any{
		"gen_ai.operation.name": "execute_tool",
		"gen_ai.tool.name":      "ping",
		"artex.tool.mutating":   false,
		"artex.duration_ns":     int64(1),
	}}); err != nil {
		t.Fatal(err)
	}
	lines := schematest.ReadLines(t, filepath.Join(dir, "agent.jsonl"), 2)
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	schematest.Check(t, audit.EventHeartbeat, lines[1:2])
}

// A record cut to the line cap may have lost its attributes and must still
// match the schema.
func TestTruncatedRecordMatchesSchema(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.Options{Dir: dir, MaxLine: 512, Heartbeat: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string]any{
		"http.request.method":       "GET",
		"http.response.status_code": 200,
		"artex.exchange_id":         "1-0001",
		"artex.signals":             slices.Repeat([]string{"scope.out"}, 100),
	}
	if err := log.Emit(audit.StreamTarget, audit.Event{Name: audit.EventHTTP, Body: strings.Repeat("x", 2048), Attrs: attrs}); err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	lines := schematest.ReadLines(t, filepath.Join(dir, "target.jsonl"), 1)
	if !strings.Contains(string(lines[0]), `"artex.truncated":true`) || strings.Contains(string(lines[0]), "artex.exchange_id") {
		t.Fatalf("record not cut down to its envelope: %s", lines[0])
	}
	if err := schematest.Validate(lines[0]); err != nil {
		t.Errorf("truncated record: %v\n%s", err, lines[0])
	}
}

// Every fixture matches the schema, and every event the schema names has a
// fixture unless it is not emitted yet.
func TestFixturesCoverSchema(t *testing.T) {
	notEmitted := map[string]bool{"artex.hook": true, "artex.model_request": true}
	raw, err := os.ReadFile(schematest.SchemaPath())
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			EventName struct {
				Enum []string `json:"enum"`
			} `json:"event_name"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(schematest.FixtureDir(), "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		for i, line := range schematest.ReadLines(t, f, 1) {
			if err := schematest.Validate(line); err != nil {
				t.Errorf("%s line %d: %v", filepath.Base(f), i+1, err)
			}
			var rec struct {
				EventName     string `json:"event_name"`
				SchemaVersion string `json:"artex.schema_version"`
			}
			if err := json.Unmarshal(line, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.SchemaVersion != audit.SchemaVersion {
				t.Errorf("%s line %d has schema version %q, the writer %q; run the fixture tests with -update", filepath.Base(f), i+1, rec.SchemaVersion, audit.SchemaVersion)
			}
			seen[rec.EventName] = true
		}
	}
	for _, name := range schema.Properties.EventName.Enum {
		if !seen[name] && !notEmitted[name] {
			t.Errorf("no fixture has a %s record", name)
		}
		if seen[name] && notEmitted[name] {
			t.Errorf("%s has a fixture; drop it from notEmitted", name)
		}
	}
}

func TestSchemaRejectsDrift(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(schematest.FixtureDir(), "artex.alert.audit.tamper.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	if err := schematest.Validate([]byte(line)); err != nil {
		t.Fatalf("fixture does not validate: %v", err)
	}
	for name, edit := range map[string][2]string{
		"undeclared key":         {`"security_rule.name"`, `"security_rule.nmae"`},
		"severity text mismatch": {`"severity_text":"ERROR"`, `"severity_text":"WARN"`},
		"alert severity mapping": {`"artex.alert.severity":"high"`, `"artex.alert.severity":"warning"`},
		"type change":            {`"artex.traffic.deleted":12`, `"artex.traffic.deleted":"12"`},
		"event on wrong stream":  {`"event_name":"artex.alert"`, `"event_name":"artex.tunnel"`},
		"time without nanos":     {`00:00:00.000000000Z`, `00:00:00Z`},
		"unknown stream":         {`"artex.stream":"agent"`, `"artex.stream":"audit"`},
		"missing required":       {`"log.record.uid":"01KDX0000000000000000000AA",`, ``},
	} {
		bad := strings.Replace(line, edit[0], edit[1], 1)
		if bad == line {
			t.Fatalf("%s: edit did not apply", name)
		}
		if err := schematest.Validate([]byte(bad)); err == nil {
			t.Errorf("%s: schema accepted %s", name, bad)
		}
	}
}
