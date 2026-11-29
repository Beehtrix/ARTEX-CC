package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func setWrapup(t *testing.T, s *Store, expID int64, sig tools.WrapupSignal) *tools.Wrapup {
	t.Helper()
	rows, err := s.SetWrapup(context.Background(), expID, sig)
	if err != nil {
		t.Fatalf("SetWrapup(%+v): %v", sig, err)
	}
	return tools.ResolveWrapup(rows)
}

func wrapupRow(t *testing.T, s *Store, expID int64, window string) tools.WrapupRow {
	t.Helper()
	rows, err := s.GetWrapup(context.Background(), expID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows.Rows {
		if r.Window == window {
			return r
		}
	}
	t.Fatalf("no %s row", window)
	return tools.WrapupRow{}
}

func wrapupChanges(t *testing.T, s *Store, taskID, expID int64, after tools.ChangeCursor) []map[string]any {
	t.Helper()
	changes, err := s.ListChanges(context.Background(), expID, taskID, after, 100)
	if err != nil {
		t.Fatal(err)
	}
	return changesByKind(changes)["wrapup"]
}

// backdate moves a window's expiry into the past, as time passing would.
func backdate(t *testing.T, s *Store, expID int64, window string) {
	t.Helper()
	if _, err := s.ExecContext(context.Background(),
		`UPDATE engagement_wrapup SET expires_at = now() - interval '1 minute', resets_at = now() - interval '1 minute'
		 WHERE exploration_id = $1 AND limit_window = $2`, expID, window); err != nil {
		t.Fatal(err)
	}
}

func TestWrapupAutomaticLifecycle(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	taskID, expID := testEngagement(t, s, "wrapup-auto")

	rows, err := s.GetWrapup(ctx, expID)
	if err != nil || len(rows.Rows) != 0 || rows.Now.IsZero() || tools.ResolveWrapup(rows).Level != tools.WrapupNone {
		t.Fatalf("fresh engagement wrap-up = %+v, %v", rows, err)
	}

	cursor := overviewCursor(t, s, expID)
	util := 0.86
	resets := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	soft := tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "five-hour window at 86%", Source: "runner", Window: tools.WindowFiveHour, Utilization: &util, ResetsAt: &resets}
	w := setWrapup(t, s, expID, soft)
	if w.Level != tools.WrapupSoft || w.Window != tools.WindowFiveHour || w.SetAt == nil || *w.Utilization != util || !w.ResetsAt.Equal(resets) || !w.ExpiresAt.Equal(resets) {
		t.Fatalf("after soft = %+v", w)
	}
	first := wrapupRow(t, s, expID, tools.WindowFiveHour)
	got := wrapupChanges(t, s, taskID, expID, cursor)
	if len(got) != 1 || got[0]["level"] != tools.WrapupSoft || got[0]["window"] != tools.WindowFiveHour || got[0]["change"] != "new" || got[0]["active"] != true || got[0]["checklist"] == nil {
		t.Fatalf("list_changes wrapup after soft = %v", got)
	}

	cursor = overviewCursor(t, s, expID)
	util = 0.88
	soft.Reason = "five-hour window at 88%"
	setWrapup(t, s, expID, soft)
	r := wrapupRow(t, s, expID, tools.WindowFiveHour)
	if *r.Utilization != 0.88 || !r.SignaledAt.After(*first.SignaledAt) || !r.UpdatedAt.Equal(*first.UpdatedAt) {
		t.Errorf("repeated signal = %+v, want refreshed fields and the old updated_at", r)
	}
	if got := wrapupChanges(t, s, taskID, expID, cursor); len(got) != 0 {
		t.Errorf("a repeated level counted as a change: %v", got)
	}

	week := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupHard, Reason: "weekly window spent", Source: "runner", Window: tools.WindowSevenDay, ResetsAt: &week})
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "runner", Window: tools.WindowFiveHour})
	if w.Level != tools.WrapupHard || w.Window != tools.WindowSevenDay || len(w.Windows) != 1 {
		t.Errorf("after five_hour clears = %+v, want seven_day hard alone", w)
	}
	if got := wrapupChanges(t, s, taskID, expID, cursor); len(got) != 2 {
		t.Errorf("list_changes after seven_day set and five_hour clear = %v", got)
	}
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "runner", Window: tools.WindowSevenDay})
	if w.Level != tools.WrapupNone || w.Last == nil || w.Last.Level != tools.WrapupHard || w.Last.EndedBy != "runner" {
		t.Fatalf("after every window clears = %+v", w)
	}
}

func TestWrapupReactivatesAfterExpiry(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	taskID, expID := testEngagement(t, s, "wrapup-expiry")
	resets := time.Now().Add(time.Hour)
	sig := tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "near", Source: "runner", Window: tools.WindowFiveHour, ResetsAt: &resets}
	setWrapup(t, s, expID, sig)
	first := wrapupRow(t, s, expID, tools.WindowFiveHour)

	backdate(t, s, expID, tools.WindowFiveHour)
	rows, err := s.GetWrapup(context.Background(), expID)
	if err != nil {
		t.Fatal(err)
	}
	if w := tools.ResolveWrapup(rows); w.Level != tools.WrapupNone || w.Last == nil || w.Last.EndedBy != "expired" {
		t.Fatalf("past its expiry by the database clock = %+v", w)
	}

	cursor := overviewCursor(t, s, expID)
	time.Sleep(10 * time.Millisecond)
	later := time.Now().Add(5 * time.Hour)
	sig.ResetsAt = &later
	setWrapup(t, s, expID, sig)
	r := wrapupRow(t, s, expID, tools.WindowFiveHour)
	if !r.SetAt.After(*first.SetAt) || !r.UpdatedAt.After(*first.UpdatedAt) {
		t.Errorf("re-crossing after expiry = %+v, want fresh set_at and updated_at", r)
	}
	if got := wrapupChanges(t, s, taskID, expID, cursor); len(got) != 1 || got[0]["active"] != true {
		t.Errorf("list_changes after re-crossing = %v", got)
	}
}

func TestWrapupOperatorClearAndAgentAuthority(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "wrapup-authority")
	resets := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	limit := tools.WrapupSignal{Level: tools.WrapupHard, Reason: "limit", Source: "runner", Window: tools.WindowFiveHour, ResetsAt: &resets}
	setWrapup(t, s, expID, limit)

	if _, err := s.SetWrapup(ctx, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "agent a", Window: tools.WindowManual, ByAgent: true}); !errors.Is(err, tools.ErrWrapupNotYours) {
		t.Errorf("an agent cleared an automatic wrap-up: %v", err)
	}
	w := setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: tools.OriginWebUI, Window: tools.WindowManual})
	if w.Level != tools.WrapupNone {
		t.Fatalf("operator clear = %+v", w)
	}
	if r := wrapupRow(t, s, expID, tools.WindowFiveHour); r.SuppressedUntil == nil || !r.SuppressedUntil.Equal(resets) {
		t.Errorf("five_hour suppressed until %v, want %v", r.SuppressedUntil, resets)
	}
	if w := setWrapup(t, s, expID, limit); w.Level != tools.WrapupNone {
		t.Errorf("a suppressed window took a signal: %+v", w)
	}

	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "context low", Source: "agent a", Window: tools.WindowManual, ByAgent: true})
	if w.Level != tools.WrapupSoft || w.ExpiresAt == nil || w.ExpiresAt.Sub(*w.SetAt) != tools.AgentWrapupTTL {
		t.Errorf("agent request = %+v", w)
	}
	w = setWrapup(t, s, expID, tools.WrapupSignal{Level: tools.WrapupNone, Source: "agent b", Window: tools.WindowManual, ByAgent: true})
	if w.Level != tools.WrapupNone {
		t.Errorf("an agent clearing an agent's request = %+v", w)
	}
}

func TestWrapupIsPerEngagement(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, a := testEngagement(t, s, "wrapup-a")
	_, b := testEngagement(t, s, "wrapup-b")
	setWrapup(t, s, a, tools.WrapupSignal{Level: tools.WrapupHard, Reason: "stop", Source: "web-ui", Window: tools.WindowManual})
	rows, err := s.GetWrapup(ctx, b)
	if err != nil || len(rows.Rows) != 0 {
		t.Errorf("other engagement = %+v, %v", rows, err)
	}
}

func TestWrapupConcurrentSignals(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "wrapup-concurrent")
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	windows := []string{tools.WindowFiveHour, tools.WindowSevenDay}
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sig := tools.WrapupSignal{Level: tools.WrapupSoft, Reason: "near", Source: "runner", Window: windows[i%2]}
			if i%4 >= 2 {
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
