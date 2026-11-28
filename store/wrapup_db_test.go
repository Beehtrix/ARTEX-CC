package store

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func setWrapup(t *testing.T, s *Store, expID int64, sig tools.WrapupSignal) *tools.Wrapup {
	t.Helper()
	w, err := s.SetWrapup(context.Background(), expID, sig)
	if err != nil {
		t.Fatalf("SetWrapup(%+v): %v", sig, err)
	}
	return w
}

func wrapupChanges(t *testing.T, s *Store, taskID, expID int64, after tools.ChangeCursor) []map[string]any {
	t.Helper()
	changes, err := s.ListChanges(context.Background(), expID, taskID, after, 100)
	if err != nil {
		t.Fatal(err)
	}
	return changesByKind(changes)["wrapup"]
}

func TestWrapupAutomaticLifecycle(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	taskID, expID := testEngagement(t, s, "wrapup-auto")

	w, err := s.GetWrapup(ctx, expID)
	if err != nil || w.Level != tools.WrapupNone || w.SetAt != nil {
		t.Fatalf("fresh engagement wrap-up = %+v, %v", w, err)
	}

	cursor := overviewCursor(t, s, expID)
	util := 0.86
	resets := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	soft := tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "five-hour window at 86%", Source: "runner", Window: tools.WindowFiveHour, Utilization: &util, ResetsAt: &resets}
	w = setWrapup(t, s, expID, soft)
	if w.Level != tools.WrapupSoft || w.Window != tools.WindowFiveHour || w.SetAt == nil || *w.Utilization != util || !w.ResetsAt.Equal(resets) {
		t.Fatalf("after soft = %+v", w)
	}
	setAt := *w.SetAt
	got := wrapupChanges(t, s, taskID, expID, cursor)
	if len(got) != 1 || got[0]["level"] != tools.WrapupSoft || got[0]["change"] != "new" || got[0]["checklist"] == nil {
		t.Fatalf("list_changes wrapup after soft = %v", got)
	}

	cursor = overviewCursor(t, s, expID)
	util = 0.88
	w = setWrapup(t, s, expID, soft)
	if *w.Utilization != 0.88 {
		t.Errorf("repeated signal kept utilization %v", *w.Utilization)
	}
	if got := wrapupChanges(t, s, taskID, expID, cursor); len(got) != 0 {
		t.Errorf("a repeated level counted as a change: %v", got)
	}

	hard := soft
	hard.Level, hard.Reason = tools.WrapupHard, "five-hour window at 96%"
	w = setWrapup(t, s, expID, hard)
	if w.Level != tools.WrapupHard || !w.SetAt.Equal(setAt) {
		t.Errorf("after hard = %+v, want set_at kept at %v", w, setAt)
	}
	if got := wrapupChanges(t, s, taskID, expID, cursor); len(got) != 1 || got[0]["change"] != "updated" || got[0]["level"] != tools.WrapupHard {
		t.Errorf("list_changes wrapup after hard = %v", got)
	}

	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "runner", Window: tools.WindowFiveHour})
	if w.Level != tools.WrapupNone || w.LastLevel != tools.WrapupHard || w.ClearedAt == nil || w.ClearedBy != "runner" || w.Reason != hard.Reason {
		t.Fatalf("after clear = %+v", w)
	}
	again := setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "other", Window: tools.WindowFiveHour})
	if again.ClearedBy != "runner" || !again.ClearedAt.Equal(*w.ClearedAt) {
		t.Errorf("a second clear changed the row: %+v", again)
	}

	w = setWrapup(t, s, expID, soft)
	if w.LastLevel != "" || w.ClearedAt != nil || w.SetAt.Equal(setAt) {
		t.Errorf("set after clear = %+v, want a fresh set_at and no clear fields", w)
	}
}

func TestWrapupManualWinsOverAutomatic(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	_, expID := testEngagement(t, s, "wrapup-manual")

	setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "operator stop", Source: "web-ui", Window: tools.WindowManual})
	w := setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupHard, Reason: "limit", Source: "runner", Window: tools.WindowSevenDay})
	if w.Level != tools.WrapupSoft || w.Window != tools.WindowManual || w.Reason != "operator stop" {
		t.Errorf("automatic signal overrode a manual wrap-up: %+v", w)
	}
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "runner", Window: tools.WindowSevenDay})
	if w.Level != tools.WrapupSoft {
		t.Errorf("automatic clear ended a manual wrap-up: %+v", w)
	}
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupHard, Reason: "operator stop now", Source: "web-ui", Window: tools.WindowManual})
	if w.Level != tools.WrapupHard {
		t.Errorf("manual escalation = %+v", w)
	}
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "web-ui", Window: tools.WindowManual})
	if w.Level != tools.WrapupNone || w.LastLevel != tools.WrapupHard || w.ClearedBy != "web-ui" {
		t.Errorf("manual clear = %+v", w)
	}
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "limit", Source: "runner", Window: tools.WindowSevenDay})
	if w.Level != tools.WrapupSoft || w.Window != tools.WindowSevenDay {
		t.Errorf("automatic signal after a manual clear = %+v", w)
	}
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "web-ui", Window: tools.WindowManual})
	if w.Level != tools.WrapupNone {
		t.Errorf("manual clear of an automatic wrap-up = %+v", w)
	}
}

func TestWrapupIsPerEngagement(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, a := testEngagement(t, s, "wrapup-a")
	_, b := testEngagement(t, s, "wrapup-b")
	setWrapup(t, s, a, tools.WrapupSignal{Level: tools.WrapupHard, Reason: "stop", Source: "web-ui", Window: tools.WindowManual})
	if w, err := s.GetWrapup(ctx, b); err != nil || w.Level != tools.WrapupNone {
		t.Errorf("other engagement = %+v, %v", w, err)
	}
}

func TestWrapupConcurrentSignals(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "wrapup-concurrent")
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sig := tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "near", Source: "runner", Window: tools.WindowFiveHour}
			if i%2 == 1 {
				sig.Level = tools.WrapupNone
			}
			if _, err := s.SetWrapup(ctx, expID, sig); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
