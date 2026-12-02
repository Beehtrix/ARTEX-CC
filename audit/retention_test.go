package audit

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseRetention(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"0":     0,
		"7d":    7 * 24 * time.Hour,
		"1d12h": 36 * time.Hour,
		"36h":   36 * time.Hour,
		"90m":   90 * time.Minute,
	} {
		got, err := ParseRetention(in)
		if err != nil || got != want {
			t.Errorf("ParseRetention(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"d", "7", "-1h", "7days", "x1d", "1.5d"} {
		if _, err := ParseRetention(in); err == nil {
			t.Errorf("ParseRetention(%q) accepted", in)
		}
	}
}

func TestParseBytes(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "1024": 1024, "500MiB": 500 << 20, "2GiB": 2 << 30, "4 KiB": 4 << 10} {
		got, err := ParseBytes(in)
		if err != nil || got != want {
			t.Errorf("ParseBytes(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"-1", "1MB", "MiB", "1.5GiB"} {
		if _, err := ParseBytes(in); err == nil {
			t.Errorf("ParseBytes(%q) accepted", in)
		}
	}
}

func TestRetentionFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	r, err := RetentionFromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range Streams {
		if r[s] != (StreamRetention{MaxAge: DefaultRetention}) {
			t.Errorf("default %s = %+v", s, r[s])
		}
	}

	r, err = RetentionFromEnv(env(map[string]string{
		"ARTEX_AUDIT_RETENTION":                 "30d",
		"ARTEX_AUDIT_RETENTION_ANTHROPIC":       "0",
		"ARTEX_AUDIT_RETENTION_TARGET":          "2d",
		"ARTEX_AUDIT_RETENTION_BYTES":           "1GiB",
		"ARTEX_AUDIT_RETENTION_BYTES_AGENT":     "10MiB",
		"ARTEX_AUDIT_RETENTION_BYTES_ANTHROPIC": "0",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := Retention{
		StreamTarget:    {MaxAge: 48 * time.Hour, MaxBytes: 1 << 30},
		StreamAgent:     {MaxAge: 30 * 24 * time.Hour, MaxBytes: 10 << 20},
		StreamAnthropic: {},
	}
	for _, s := range Streams {
		if r[s] != want[s] {
			t.Errorf("%s = %+v, want %+v", s, r[s], want[s])
		}
	}

	if _, err := RetentionFromEnv(env(map[string]string{"ARTEX_AUDIT_RETENTION_AGENT": "soon"})); err == nil || !strings.Contains(err.Error(), "ARTEX_AUDIT_RETENTION_AGENT") {
		t.Errorf("bad override error = %v", err)
	}
}

// writeRotated creates a rotated generation of stream holding one record at t,
// gzipped or not, and returns its path.
func writeRotated(t *testing.T, dir string, s Stream, at time.Time, gz bool, size int) string {
	t.Helper()
	line := `{"time":"` + at.UTC().Format(timeLayout) + `","pad":"` + strings.Repeat("x", size) + `"}` + "\n"
	p := filepath.Join(dir, string(s)+".jsonl."+at.UTC().Format("20060102T150405Z"))
	if err := os.WriteFile(p, []byte(line), fileMode); err != nil {
		t.Fatal(err)
	}
	if gz {
		if err := gzipFile(p); err != nil {
			t.Fatal(err)
		}
		p += ".gz"
	}
	return p
}

func pruneEvents(t *testing.T, l *Log, s Stream) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range readLines(t, filepath.Join(l.Dir(), string(s)+".jsonl")) {
		if len(line) == 0 {
			continue
		}
		if m := decode(t, line); m["event_name"] == EventAuditPruned {
			out = append(out, m)
		}
	}
	return out
}

func remaining(t *testing.T, dir string, s Stream) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, string(s)+".jsonl*"))
	for i := range m {
		m[i] = filepath.Base(m[i])
	}
	slices.Sort(m)
	return m
}

func TestPruneByAge(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := openTest(t, Options{now: func() time.Time { return now }})
	dir := l.Dir()
	old1 := writeRotated(t, dir, StreamTarget, now.Add(-10*24*time.Hour), true, 10)
	old2 := writeRotated(t, dir, StreamTarget, now.Add(-8*24*time.Hour), true, 10)
	keep := writeRotated(t, dir, StreamTarget, now.Add(-6*24*time.Hour), true, 10)
	recent := writeRotated(t, dir, StreamTarget, now.Add(-time.Hour), false, 10)

	l.prune(Retention{StreamTarget: {MaxAge: 7 * 24 * time.Hour}})

	got := remaining(t, dir, StreamTarget)
	want := []string{"target.jsonl", filepath.Base(recent), filepath.Base(keep)}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("remaining %v, want %v", got, want)
	}
	for _, p := range []string{old1, old2} {
		if exists(p) {
			t.Errorf("%s not pruned", p)
		}
	}
	evs := pruneEvents(t, l, StreamTarget)
	if len(evs) != 1 {
		t.Fatalf("%d prune events, want 1", len(evs))
	}
	ev := evs[0]
	if ev["artex.audit_pruned.files"] != float64(2) || ev["artex.audit_pruned.bytes"].(float64) <= 0 {
		t.Errorf("prune event counts: %v", ev)
	}
	if ev["artex.audit_pruned.oldest_kept"] != now.Add(-6*24*time.Hour).Format(timeLayout) {
		t.Errorf("oldest_kept = %v", ev["artex.audit_pruned.oldest_kept"])
	}
	if ev["artex.stream"] != "target" || ev["time"] != now.Format(timeLayout) {
		t.Errorf("prune event stream/time: %v", ev)
	}

	l.prune(Retention{StreamTarget: {MaxAge: 7 * 24 * time.Hour}})
	if n := len(pruneEvents(t, l, StreamTarget)); n != 1 {
		t.Errorf("second prune with nothing to delete wrote an event: %d", n)
	}
}

func TestPruneByteCapOldestFirst(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := openTest(t, Options{now: func() time.Time { return now }})
	dir := l.Dir()
	var paths []string
	for i := 5; i >= 1; i-- {
		paths = append(paths, writeRotated(t, dir, StreamAgent, now.Add(-time.Duration(i)*time.Hour), false, 1000))
	}
	if err := l.Emit(StreamAgent, Event{Name: "x", Body: strings.Repeat("y", 500)}); err != nil {
		t.Fatal(err)
	}
	var size int64
	for _, p := range paths[3:] {
		st, _ := os.Stat(p)
		size += st.Size()
	}
	st, _ := os.Stat(filepath.Join(dir, "agent.jsonl"))
	limit := size + st.Size()

	l.prune(Retention{StreamAgent: {MaxBytes: limit}})

	for i, p := range paths {
		if exists(p) != (i >= 3) {
			t.Errorf("%s exists=%v", filepath.Base(p), exists(p))
		}
	}
	evs := pruneEvents(t, l, StreamAgent)
	if len(evs) != 1 || evs[0]["artex.audit_pruned.files"] != float64(3) {
		t.Fatalf("prune events %v", evs)
	}
}

func TestPruneNeverDeletesLiveFile(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := openTest(t, Options{now: func() time.Time { return now }})
	dir := l.Dir()
	if err := l.Emit(StreamTarget, Event{Name: "x", Body: strings.Repeat("y", 2000)}); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "target.jsonl")
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(live, old, old); err != nil {
		t.Fatal(err)
	}
	rot := writeRotated(t, dir, StreamTarget, now.Add(-time.Minute), false, 10)

	l.prune(Retention{StreamTarget: {MaxAge: time.Second, MaxBytes: 1}})

	if !exists(live) {
		t.Fatal("live file deleted")
	}
	if exists(rot) {
		t.Error("rotated file over the cap kept")
	}
	if err := l.Emit(StreamTarget, Event{Name: "after"}); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, live)
	if decode(t, lines[len(lines)-1])["event_name"] != "after" {
		t.Error("live file not written after prune")
	}
}

func TestPruneZeroKeepsForeverAndPerStream(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := openTest(t, Options{now: func() time.Time { return now }})
	dir := l.Dir()
	ancient := now.Add(-365 * 24 * time.Hour)
	target := writeRotated(t, dir, StreamTarget, ancient, true, 10)
	agent := writeRotated(t, dir, StreamAgent, ancient, true, 10)
	anthropic := writeRotated(t, dir, StreamAnthropic, ancient, true, 10)

	l.prune(Retention{StreamTarget: {}, StreamAgent: {MaxAge: 24 * time.Hour}, StreamAnthropic: {MaxAge: 400 * 24 * time.Hour}})

	if !exists(target) {
		t.Error("retention 0 pruned the target stream")
	}
	if exists(agent) {
		t.Error("agent override did not prune")
	}
	if !exists(anthropic) {
		t.Error("anthropic override pruned a file inside its retention")
	}
	if len(pruneEvents(t, l, StreamTarget)) != 0 || len(pruneEvents(t, l, StreamAnthropic)) != 0 || len(pruneEvents(t, l, StreamAgent)) != 1 {
		t.Error("prune events in the wrong streams")
	}
}

func TestPruneIgnoresForeignAndInProgressFiles(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := openTest(t, Options{now: func() time.Time { return now }})
	dir := l.Dir()
	ancient := now.Add(-365 * 24 * time.Hour)
	tmp := writeRotated(t, dir, StreamTarget, ancient, false, 10)
	if err := os.Rename(tmp, tmp+".gz.tmp"); err != nil {
		t.Fatal(err)
	}
	busy := writeRotated(t, dir, StreamTarget, ancient.Add(time.Hour), false, 10)
	l.files[StreamTarget].compressing[busy] = true
	foreign := filepath.Join(dir, "target.jsonl.backup")
	if err := os.WriteFile(foreign, []byte("x"), fileMode); err != nil {
		t.Fatal(err)
	}

	l.prune(Retention{StreamTarget: {MaxAge: time.Hour}})

	for _, p := range []string{tmp + ".gz.tmp", busy, foreign} {
		if !exists(p) {
			t.Errorf("%s deleted", filepath.Base(p))
		}
	}
}

func TestStartRetentionEmitsConfigAndPrunes(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := openTest(t, Options{now: func() time.Time { return now }})
	old := writeRotated(t, l.Dir(), StreamAnthropic, now.Add(-8*24*time.Hour), true, 10)
	r := Retention{
		StreamTarget:    {MaxAge: DefaultRetention},
		StreamAgent:     {MaxAge: 0, MaxBytes: 1 << 20},
		StreamAnthropic: {MaxAge: DefaultRetention},
	}
	l.StartRetention(r)
	l.Close()

	if exists(old) {
		t.Error("startup prune did not run")
	}
	hashes := map[string]bool{}
	for _, s := range Streams {
		lines := readLines(t, filepath.Join(l.Dir(), string(s)+".jsonl"))
		ev := decode(t, lines[0])
		if ev["event_name"] != EventAuditConfig {
			t.Fatalf("%s first record %v", s, ev["event_name"])
		}
		if ev["artex.audit_config.retention_s"] != float64(r[s].MaxAge/time.Second) || ev["artex.audit_config.max_bytes"] != float64(r[s].MaxBytes) {
			t.Errorf("%s config event %v", s, ev)
		}
		h, _ := ev["artex.audit_config.hash"].(string)
		if len(h) != 64 {
			t.Errorf("%s hash %q", s, h)
		}
		hashes[h] = true
	}
	if len(hashes) != 1 {
		t.Errorf("streams disagree on the config hash: %v", hashes)
	}
	if len(pruneEvents(t, l, StreamAnthropic)) != 1 {
		t.Error("no prune event for the startup prune")
	}

	other := Retention{StreamTarget: {MaxAge: time.Hour}, StreamAgent: r[StreamAgent], StreamAnthropic: r[StreamAnthropic]}
	if l.configHash(r) == l.configHash(other) {
		t.Error("config hash ignores retention")
	}
	if l.configHash(r) != l.configHash(Retention{StreamAnthropic: r[StreamAnthropic], StreamAgent: r[StreamAgent], StreamTarget: r[StreamTarget]}) {
		t.Error("config hash is not deterministic")
	}
}
