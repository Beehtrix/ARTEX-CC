package audit

import (
	"slices"
	"sync"
	"testing"
	"time"
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func openDetect(t *testing.T, opts Options) (*Log, *recordingSink, *testClock) {
	t.Helper()
	clock := &testClock{t: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)}
	sink := &recordingSink{}
	opts.now = clock.now
	opts.Sinks = []Sink{sink}
	opts.Heartbeat = time.Hour
	return openTest(t, opts), sink, clock
}

func (s *recordingSink) alerts() []*Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*Record
	for _, r := range s.recs {
		if r.Name == EventAlert {
			out = append(out, r)
		}
	}
	return out
}

var (
	ruleOut  = Rule{Name: "scope.out", Description: "Host outside the scope", Category: "scope"}
	ruleBody = Rule{Name: "body.large", Description: "Large request body", Category: "exfil"}
)

func TestAlertSeverityMapping(t *testing.T) {
	for sev, want := range map[AlertSeverity]Severity{
		AlertInfo:     SeverityInfo,
		AlertNotice:   SeverityInfo,
		AlertWarning:  SeverityWarn,
		AlertHigh:     SeverityError,
		AlertCritical: SeverityError,
	} {
		if got := sev.Severity(); got != want {
			t.Errorf("%s: %v, want %v", sev, got, want)
		}
	}
	ev := Alert{Rule: ruleOut, Severity: AlertNotice, Reason: "why", Identity: "ops/a", Attrs: map[string]any{"server.address": "x"}}.Event()
	if ev.Name != EventAlert || ev.Body != "why" || ev.Severity != SeverityInfo {
		t.Errorf("event %+v", ev)
	}
	for k, want := range map[string]any{"security_rule.name": "scope.out", "artex.alert.severity": "notice", "artex.identity": "ops/a", "server.address": "x"} {
		if ev.Attrs[k] != want {
			t.Errorf("%s = %v, want %v", k, ev.Attrs[k], want)
		}
	}
	for _, k := range []string{"artex.registered_domain", "artex.subject_event_id", "artex.exchange_id"} {
		if _, ok := ev.Attrs[k]; ok {
			t.Errorf("empty %s set", k)
		}
	}
}

func TestAlertDedup(t *testing.T) {
	l, sink, clock := openDetect(t, Options{})
	raise := func(id, domain string) {
		t.Helper()
		if err := l.Alert(StreamTarget, Alert{Rule: ruleOut, Severity: AlertWarning, Reason: "out", Identity: id, Domain: domain}); err != nil {
			t.Fatal(err)
		}
	}
	raise("ops/a", "evil.test")
	clock.add(time.Minute)
	raise("ops/a", "evil.test")
	raise("", "evil.test")
	raise("ops/a", "other.test")
	clock.add(time.Minute)
	raise("ops/a", "evil.test")
	got := sink.alerts()
	if len(got) != 3 {
		t.Fatalf("%d alerts written, want 3", len(got))
	}
	if _, ok := got[1].Attrs["artex.identity"]; ok {
		t.Error("anonymous alert carries an identity")
	}
	for _, r := range got {
		if r.Attrs["artex.alert.count"] != int64(1) {
			t.Errorf("count %v, want 1", r.Attrs["artex.alert.count"])
		}
	}

	clock.add(DedupWindow)
	l.flushAlerts(false)
	got = sink.alerts()
	if len(got) != 4 {
		t.Fatalf("%d alerts after the window, want 4", len(got))
	}
	sum := got[3]
	start := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	if sum.Attrs["artex.alert.count"] != int64(3) || sum.Attrs["artex.alert.first_seen"] != start.Format(timeLayout) ||
		sum.Attrs["artex.alert.last_seen"] != start.Add(2*time.Minute).Format(timeLayout) || !sum.Time.Equal(start.Add(2*time.Minute)) {
		t.Errorf("summary %v at %v", sum.Attrs, sum.Time)
	}

	l.flushAlerts(false)
	if n := len(sink.alerts()); n != 4 {
		t.Errorf("a flush with nothing pending wrote %d alerts", n-4)
	}
	clock.add(DedupWindow)
	l.flushAlerts(false)
	raise("ops/a", "evil.test")
	got = sink.alerts()
	if len(got) != 5 || got[4].Attrs["artex.alert.count"] != int64(1) {
		t.Errorf("a key idle for a window did not start again: %d alerts, last %v", len(got), got[len(got)-1].Attrs)
	}
}

func TestAlertRepeatsWrittenOnClose(t *testing.T) {
	l, sink, _ := openDetect(t, Options{})
	for range 3 {
		if err := l.Alert(StreamAgent, Alert{Rule: ruleOut, Severity: AlertWarning, Reason: "out"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	got := sink.alerts()
	if len(got) != 2 || got[1].Attrs["artex.alert.count"] != int64(3) || got[1].Stream != StreamAgent {
		t.Fatalf("got %d alerts, last %v", len(got), got[len(got)-1].Attrs)
	}
}

func TestAlertHigherSeverityBreaksDedup(t *testing.T) {
	l, sink, _ := openDetect(t, Options{})
	for _, sev := range []AlertSeverity{AlertNotice, AlertNotice, AlertHigh, AlertWarning, AlertHigh} {
		if err := l.Alert(StreamTarget, Alert{Rule: ruleOut, Severity: sev, Reason: "out"}); err != nil {
			t.Fatal(err)
		}
	}
	got := sink.alerts()
	if len(got) != 2 || got[1].Attrs["artex.alert.severity"] != "high" || got[1].Severity != SeverityError || got[1].Attrs["artex.alert.count"] != int64(3) {
		t.Fatalf("got %d alerts, last %v", len(got), got[len(got)-1].Attrs)
	}
}

func TestCorrelationRaisesSeverity(t *testing.T) {
	corr := Correlation{Name: "exfil.out_of_scope_body", Signals: []string{"scope.out", "body.large"}, Window: 5 * time.Minute, Severity: AlertHigh}
	l, sink, clock := openDetect(t, Options{Correlations: []Correlation{corr}})
	raise := func(r Rule, id, subject string) {
		t.Helper()
		if err := l.Alert(StreamTarget, Alert{Rule: r, Severity: AlertWarning, Reason: r.Name, Identity: id, SubjectEventID: subject}); err != nil {
			t.Fatal(err)
		}
	}
	const subjOut = "01KDX0000000000000000000S1"
	raise(ruleOut, "ops/a", subjOut)
	clock.add(4 * time.Minute)
	raise(ruleBody, "ops/b", "")
	raise(ruleBody, "ops/a", "01KDX0000000000000000000S2")
	got := sink.alerts()
	if len(got) != 3 {
		t.Fatalf("%d alerts, want 3", len(got))
	}
	if got[1].Attrs["artex.alert.severity"] != "warning" {
		t.Errorf("another identity's alert was correlated: %v", got[1].Attrs)
	}
	c := got[2]
	if c.Attrs["artex.alert.severity"] != "high" || c.Severity != SeverityError || c.Attrs["artex.alert.correlation"] != corr.Name ||
		!slices.Equal(c.Attrs["artex.alert.related_event_ids"].([]string), []string{subjOut}) {
		t.Errorf("correlated alert %v", c.Attrs)
	}

	clock.add(2 * time.Minute)
	raise(ruleBody, "ops/c", "")
	clock.add(DedupWindow)
	raise(ruleOut, "ops/c", "")
	got = sink.alerts()
	if last := got[len(got)-1]; last.Attrs["artex.alert.severity"] != "warning" {
		t.Errorf("correlated outside the window: %v", last.Attrs)
	}
}

func TestDetectorsRunOnRecords(t *testing.T) {
	var calls int
	det := DetectorFunc(func(rec *Record) []Alert {
		calls++
		if rec.Name != EventHTTP {
			return nil
		}
		return []Alert{{Rule: ruleOut, Severity: AlertWarning, Reason: "out of scope"}}
	})
	l, sink, _ := openDetect(t, Options{Detectors: []Detector{det}})
	if err := l.Emit(StreamTarget, Event{Name: EventHTTP, Body: "GET", Attrs: map[string]any{
		"artex.exchange_id":                 "1-0001",
		"artex.registered_domain":           "evil.test",
		"artex.identity":                    "ops/a",
		"artex.attribution.identity_trust":  "claimed",
		"artex.attribution.identity_source": "proxy_tag",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := l.Emit(StreamAgent, Event{Name: EventToolCall, Body: "ping"}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("detector ran %d times, want 2 (not on its own alert)", calls)
	}
	got := sink.alerts()
	if len(got) != 1 {
		t.Fatalf("%d alerts", len(got))
	}
	subject := sink.recs[0]
	a := got[0]
	if a.Stream != StreamTarget || !a.Time.Equal(subject.Time) {
		t.Errorf("alert on %s at %v", a.Stream, a.Time)
	}
	for k, want := range map[string]any{
		"artex.subject_event_id":           subject.UID,
		"artex.exchange_id":                "1-0001",
		"artex.registered_domain":          "evil.test",
		"artex.identity":                   "ops/a",
		"artex.attribution.identity_trust": "claimed",
	} {
		if a.Attrs[k] != want {
			t.Errorf("%s = %v, want %v", k, a.Attrs[k], want)
		}
	}
}

func TestFlushForgetsIdleState(t *testing.T) {
	corr := Correlation{Name: "c", Signals: []string{"scope.out", "body.large"}, Window: 5 * time.Minute, Severity: AlertHigh}
	l, _, clock := openDetect(t, Options{Correlations: []Correlation{corr}})
	if err := l.Alert(StreamTarget, Alert{Rule: ruleOut, Severity: AlertWarning, Reason: "out", Identity: "ops/a"}); err != nil {
		t.Fatal(err)
	}
	clock.add(DedupWindow)
	l.flushAlerts(false)
	l.detect.mu.Lock()
	defer l.detect.mu.Unlock()
	if len(l.detect.states) != 0 || len(l.detect.seen) != 0 {
		t.Errorf("state kept: %d keys, %d identities", len(l.detect.states), len(l.detect.seen))
	}
}
