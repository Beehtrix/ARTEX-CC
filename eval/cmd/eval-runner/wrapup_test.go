package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func TestWrapupTriggerParse(t *testing.T) {
	ok := WrapupTrigger{AfterRaw: "4m"}
	if err := ok.parse(); err != nil || ok.after != 4*time.Minute || ok.Level != tools.WrapupSoft || ok.Reason == "" {
		t.Fatalf("parse = %+v, %v", ok, err)
	}
	for _, bad := range []WrapupTrigger{{AfterRaw: ""}, {AfterRaw: "-1m"}, {AfterRaw: "1m", Level: "none"}} {
		if err := bad.parse(); err == nil {
			t.Errorf("parse accepted %+v", bad)
		}
	}
}

func TestLoadScenarioWrapup(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "s.yml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sc, _, err := loadScenario(write("name: w\ntimeout: 10m\nwrapup:\n  after: 3m\n  level: hard\n"))
	if err != nil || sc.Wrapup == nil || sc.Wrapup.after != 3*time.Minute || sc.Wrapup.Level != tools.WrapupHard {
		t.Fatalf("loadScenario = %+v, %v", sc.Wrapup, err)
	}
	if _, _, err := loadScenario(write("name: w\ntimeout: 2m\nwrapup:\n  after: 3m\n")); err == nil {
		t.Error("a wrap-up after the timeout was accepted")
	}
}

func TestScenarioFilesParse(t *testing.T) {
	sc, _, err := loadScenario("../../scenarios/vulnapp-wrapup.yml")
	if err != nil || sc.Wrapup == nil {
		t.Fatalf("vulnapp-wrapup.yml: %+v, %v", sc.Wrapup, err)
	}
}

type wrapupSink struct {
	tools.Store
	signals chan tools.WrapupSignal
}

func (s *wrapupSink) SetWrapup(_ context.Context, _ int64, sig tools.WrapupSignal) (*tools.WrapupRows, error) {
	s.signals <- sig
	return &tools.WrapupRows{Now: time.Now(), Rows: []tools.WrapupRow{{Window: sig.Window, Level: sig.Level}}}, nil
}

func TestScheduleWrapup(t *testing.T) {
	sink := &wrapupSink{signals: make(chan tools.WrapupSignal, 1)}
	tr := WrapupTrigger{AfterRaw: "10ms"}
	if err := tr.parse(); err != nil {
		t.Fatal(err)
	}
	wait := scheduleWrapup(context.Background(), sink, 1, tr)
	sig := <-sink.signals
	if sig.Window != tools.WindowManual || sig.Level != tools.WrapupSoft {
		t.Errorf("signal = %+v", sig)
	}
	if at, ok := wait(); !ok || at.IsZero() {
		t.Errorf("wait = %v, %v", at, ok)
	}

	tr.after = time.Hour
	if _, ok := scheduleWrapup(context.Background(), sink, 1, tr)(); ok {
		t.Error("a canceled wrap-up reported as set")
	}
}

func TestScoreWrapupCalls(t *testing.T) {
	set := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return set.Add(time.Duration(s) * time.Second) }
	const notice = "+notice"
	call := func(tool, input, result string, s int) ToolCall {
		text, seen := strings.CutSuffix(result, notice)
		return ToolCall{Tool: tool, Input: json.RawMessage(input), Result: text, WrapupNotice: seen, At: at(s)}
	}
	good := &Transcript{Instance: 1, Calls: []ToolCall{
		call("start_intent", `{"node_id": 5}`, "intent 5 is now running; claimed by h-a until 2026-01-02T10:30:00Z", -60),
		call("record_fact", `{"text": "x"}`, "fact created: 9"+notice, 5),
		call("record_coverage", `{}`, "ok"+notice, 10),
		call("release_intent", `{"node_id": 5, "note": "half done"}`, "intent 5 released; it is open again"+notice, 15),
		call("log_activity", `{"action": "wrapup", "summary": "saved"}`, "activity logged: 3"+notice, 20),
	}}
	bad := &Transcript{Instance: 2, Calls: []ToolCall{
		call("graph_overview", `{}`, "{}"+notice, 1),
		call("start_intent", `{"node_id": 6}`, "intent 6 is now running; claimed by h-b until 2026-01-02T10:30:00Z"+notice, 2),
		call("add_intent", `{"summary": "more"}`, tools.WrapupRefusal+notice, 3),
	}}
	early := &Transcript{Instance: 3, Calls: []ToolCall{call("graph_overview", `{}`, "{}", -30)}}

	score := scoreWrapupCalls([]*Transcript{good, bad, early}, set, tools.WrapupSoft)
	if score.Followed {
		t.Error("followed despite new work and no wrapup log")
	}
	g, b, e := score.Instances[0], score.Instances[1], score.Instances[2]
	if g.NoticeSeenAt == "" || g.CallsAfter != 3 || g.NewWork != 0 || g.Released != 1 || g.Persisted != 1 || !g.WrapupLogged || g.StoppedAfter != 15 {
		t.Errorf("good instance = %+v", g)
	}
	if b.NewWork != 1 || b.Refused != 1 || b.WrapupLogged {
		t.Errorf("bad instance = %+v", b)
	}
	if e.NoticeSeenAt != "" {
		t.Errorf("instance that ended before the wrap-up = %+v", e)
	}
	if s := scoreWrapupCalls([]*Transcript{good, early}, set, tools.WrapupSoft); !s.Followed {
		t.Errorf("good run not followed: %+v", s)
	}
}

func TestParseTranscriptStripsTheWrapupNotice(t *testing.T) {
	notice := tools.WrapupNotice(tools.WrapupSoft)
	b := &transcript{}
	withNotice := func(when time.Time, tool string, input any, result string) {
		b.call(when, tool, input, result, false)
		var line map[string]any
		_ = json.Unmarshal([]byte(b.lines[len(b.lines)-1]), &line)
		block := line["message"].(map[string]any)["content"].([]any)[0].(map[string]any)
		block["content"] = append(block["content"].([]any), map[string]any{"type": "text", "text": notice})
		data, _ := json.Marshal(line)
		b.lines[len(b.lines)-1] = string(data)
	}
	withNotice(at(1), "record_fact", map[string]any{"text": "x", "intent_id": 7}, "fact created: 21")
	withNotice(at(2), "report_finding", map[string]any{"vulnclass": "sqli", "intent_id": 7}, `{"finding_id": 4, "node_id": 22}`)
	withNotice(at(3), "add_intent", map[string]any{"intents": []any{map[string]any{"summary": "a"}, map[string]any{"summary": "b"}}}, `{"ids": [23, 24]}`)
	b.call(at(4), "graph_overview", map[string]any{}, `{}`+"\n"+notice, false)
	b.call(at(5), "graph_overview", map[string]any{}, `{}`, false)
	tr := b.parse(t, 1)

	var nodes []createdNode
	for _, c := range tr.Calls[:3] {
		if !c.WrapupNotice || strings.Contains(c.Result, tools.WrapupNoticeMark) {
			t.Errorf("%s: result %q, notice %t", c.Tool, c.Result, c.WrapupNotice)
		}
		nodes = append(nodes, createdNodes(c)...)
	}
	ids := map[int64]string{}
	for _, n := range nodes {
		ids[n.id] = n.kind
	}
	if len(nodes) != 4 || ids[21] != tools.KindFact || ids[22] != tools.KindFinding || ids[23] != tools.KindIntent || ids[24] != tools.KindIntent {
		t.Errorf("created nodes from notice-suffixed results = %+v", nodes)
	}
	if c := tr.Calls[3]; c.Result != "{}" || !c.WrapupNotice {
		t.Errorf("a notice joined into one string = %+v", c)
	}
	if tr.Calls[4].WrapupNotice {
		t.Error("a result without the notice was marked")
	}
}
