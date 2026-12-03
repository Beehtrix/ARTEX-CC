// Package schematest checks audit records written by the real emitters
// against the published schema, audit/schema/v1.json, and against the golden
// fixtures in audit/testdata. Run a package's tests with -update to rewrite
// the fixtures it owns.
package schematest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

var update = flag.Bool("update", false, "rewrite the audit golden fixtures in audit/testdata")

const schemaURL = "https://raw.githubusercontent.com/SREsAreHumanToo/ARTEX-CC/main/audit/schema/v1.json"

// Volatile fields are replaced by these values before records are compared
// with the fixtures. Each still satisfies the schema.
var normalized = map[string]string{
	"time":                     `"2026-01-01T00:00:00.000000000Z"`,
	"log.record.uid":           `"01KDX0000000000000000000AA"`,
	"artex.exchange_id":        `"1767225600-0001"`,
	"artex.duration_ns":        `1500000`,
	"artex.heartbeat.uptime_s": `1`,
	"artex.alert.first_seen":   `"2026-01-01T00:00:00.000000000Z"`,
	"artex.alert.last_seen":    `"2026-01-01T00:00:00.000000000Z"`,
}

// Resource values for the audit.Log a fixture test opens, so the resource
// fields are stable without normalizing them.
const (
	ServiceVersion = "0.0.0-test"
	InstanceID     = "01KDX0000000000000000000ST"
)

var (
	auditDir = func() string {
		_, file, _, _ := runtime.Caller(0)
		return filepath.Dir(filepath.Dir(file))
	}()

	loadOnce sync.Once
	schema   *jsonschema.Schema
	declared map[string]bool
	patterns []*regexp.Regexp
	loadErr  error
)

// SchemaPath is the path of the v1 schema file.
func SchemaPath() string { return filepath.Join(auditDir, "schema", "v1.json") }

// FixtureDir is the directory of the golden fixtures.
func FixtureDir() string { return filepath.Join(auditDir, "testdata") }

func load() {
	raw, err := os.ReadFile(SchemaPath())
	if err != nil {
		loadErr = err
		return
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		loadErr = err
		return
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(schemaURL, doc); err != nil {
		loadErr = err
		return
	}
	if schema, loadErr = c.Compile(schemaURL); loadErr != nil {
		return
	}
	var top struct {
		Properties        map[string]json.RawMessage `json:"properties"`
		PatternProperties map[string]json.RawMessage `json:"patternProperties"`
	}
	if loadErr = json.Unmarshal(raw, &top); loadErr != nil {
		return
	}
	declared = map[string]bool{}
	for k := range top.Properties {
		declared[k] = true
	}
	for p := range top.PatternProperties {
		patterns = append(patterns, regexp.MustCompile(p))
	}
}

// Validate checks one record against the schema and checks that every key it
// carries is declared there, so a new field cannot ship without a schema
// change.
func Validate(line []byte) error {
	loadOnce.Do(load)
	if loadErr != nil {
		return fmt.Errorf("load audit schema: %w", loadErr)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
	if err != nil {
		return err
	}
	if err := schema.Validate(inst); err != nil {
		return err
	}
	obj, _ := inst.(map[string]any)
	for k := range obj {
		if !declared[k] && !matchesPattern(k) {
			return fmt.Errorf("key %q is not declared in %s", k, filepath.Base(SchemaPath()))
		}
	}
	return nil
}

func matchesPattern(k string) bool {
	for _, p := range patterns {
		if p.MatchString(k) {
			return true
		}
	}
	return false
}

// ReadLines waits up to five seconds for path to hold at least n lines and
// returns them.
func ReadLines(t testing.TB, path string, n int) [][]byte {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		lines := readLines(t, path)
		if len(lines) >= n {
			return lines
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s has %d lines, want %d", path, len(lines), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readLines(t testing.TB, path string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines [][]byte
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		lines = append(lines, bytes.Clone(sc.Bytes()))
	}
	return lines
}

// Check validates every line, normalizes the volatile fields, applies the
// old, new string pairs in replace (for values such as a test server's port),
// and compares the result with audit/testdata/<name>.jsonl, or writes that
// file under -update.
func Check(t testing.TB, name string, lines [][]byte, replace ...string) {
	t.Helper()
	if len(lines) == 0 {
		t.Fatalf("%s: no records", name)
	}
	r := strings.NewReplacer(replace...)
	var got bytes.Buffer
	for i, line := range lines {
		if err := Validate(line); err != nil {
			t.Errorf("%s line %d does not match the schema: %v\n%s", name, i+1, err, line)
			continue
		}
		norm, err := Normalize(line)
		if err != nil {
			t.Fatalf("%s line %d: %v", name, i+1, err)
		}
		got.WriteString(r.Replace(string(norm)))
		got.WriteByte('\n')
	}
	if t.Failed() {
		return
	}
	path := filepath.Join(FixtureDir(), name+".jsonl")
	if *update {
		if err := os.WriteFile(path, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run the test with -update to create it)", err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Errorf("records differ from %s (run with -update if the change is intended):\ngot:\n%s\nwant:\n%s", path, got.Bytes(), want)
	}
}

// Normalize replaces the volatile fields of one record, keeping key order.
func Normalize(line []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("record is not a JSON object")
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key := tok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		if v, ok := normalized[key]; ok {
			val = json.RawMessage(v)
		}
		if out.Len() > 1 {
			out.WriteByte(',')
		}
		k, _ := json.Marshal(key)
		out.Write(k)
		out.WriteByte(':')
		out.Write(val)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}
