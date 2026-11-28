package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func addTestHint(t *testing.T, s *Store, expID int64, text, expiresAt string) int64 {
	t.Helper()
	payload := map[string]any{"text": text}
	if expiresAt != "" {
		payload["expires_at"] = expiresAt
	}
	id, err := s.AddNode(context.Background(), expID, KindHint, payload, 0, tools.StateHintActive, tools.OriginWebUI, nil)
	if err != nil {
		t.Fatalf("AddNode hint: %v", err)
	}
	return id
}

func overviewHintIDs(t *testing.T, s *Store, expID int64) ([]int64, int) {
	t.Helper()
	ov, err := s.GraphOverview(context.Background(), expID)
	if err != nil {
		t.Fatalf("GraphOverview: %v", err)
	}
	var ids []int64
	for _, h := range ov.Hints {
		ids = append(ids, h["id"].(int64))
	}
	return ids, ov.HintsActive
}

func hintNode(t *testing.T, s *Store, id int64) *tools.Node {
	t.Helper()
	n, err := s.NodeDetail(context.Background(), id)
	if err != nil || n == nil {
		t.Fatalf("NodeDetail(%d): %v", id, err)
	}
	return n
}

func TestConsumeHintDropsItFromOverview(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "hint-consume")
	keep := addTestHint(t, s, expID, "check /admin", "")
	used := addTestHint(t, s, expID, "try default creds", "")

	if err := s.ConsumeHint(ctx, expID, used, "qa-alice", "queued intent 7"); err != nil {
		t.Fatalf("ConsumeHint: %v", err)
	}
	ids, active := overviewHintIDs(t, s, expID)
	if len(ids) != 1 || ids[0] != keep || active != 1 {
		t.Fatalf("overview hints = %v (active %d), want only %d", ids, active, keep)
	}
	n := hintNode(t, s, used)
	if n.State != tools.StateHintConsumed || n.Payload["consumed_by"] != "qa-alice" ||
		n.Payload["consume_note"] != "queued intent 7" || n.Payload["consumed_at"] == nil {
		t.Fatalf("consumed hint = %+v", n)
	}

	err := s.ConsumeHint(ctx, expID, used, "qa-bob", "")
	if !errors.Is(err, tools.ErrHintConsumed) {
		t.Fatalf("second ConsumeHint: %v, want ErrHintConsumed", err)
	}
	if n := hintNode(t, s, used); n.Payload["consumed_by"] != "qa-alice" {
		t.Fatalf("second consume overwrote consumed_by: %+v", n.Payload)
	}
}

func TestConsumeHintRejectsOtherNodes(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "hint-consume-reject")
	_, otherExp := testEngagement(t, s, "hint-consume-reject-other")
	intent, err := s.AddNode(ctx, expID, KindIntent, map[string]any{"summary": "x"}, 5, "open", "agent", nil)
	if err != nil {
		t.Fatal(err)
	}
	hint := addTestHint(t, s, expID, "h", "")

	if err := s.ConsumeHint(ctx, expID, intent, "a", ""); !errors.Is(err, tools.ErrNotHint) {
		t.Errorf("consume intent: %v, want ErrNotHint", err)
	}
	if err := s.ConsumeHint(ctx, otherExp, hint, "a", ""); !errors.Is(err, tools.ErrNodeNotFound) {
		t.Errorf("consume from another engagement: %v, want ErrNodeNotFound", err)
	}
	if err := s.ReactivateHint(ctx, expID, hint, "web-ui", ""); !errors.Is(err, tools.ErrHintActive) {
		t.Errorf("reactivate active hint: %v, want ErrHintActive", err)
	}
}

func TestReactivateHintKeepsHistory(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "hint-reactivate")
	id := addTestHint(t, s, expID, "check backups", "")
	if err := s.ConsumeHint(ctx, expID, id, "qa-alice", "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReactivateHint(ctx, expID, id, "web-ui", "backups were never checked"); err != nil {
		t.Fatalf("ReactivateHint: %v", err)
	}

	ids, active := overviewHintIDs(t, s, expID)
	if len(ids) != 1 || ids[0] != id || active != 1 {
		t.Fatalf("overview hints = %v (active %d), want %d", ids, active, id)
	}
	ov, _ := s.GraphOverview(ctx, expID)
	if ov.Hints[0]["reactivate_reason"] != "backups were never checked" {
		t.Errorf("overview hint misses reactivate_reason: %v", ov.Hints[0])
	}
	if _, ok := ov.Hints[0]["history"]; ok {
		t.Errorf("overview hint carries history: %v", ov.Hints[0])
	}

	n := hintNode(t, s, id)
	if n.State != tools.StateHintActive || n.Payload["consumed_by"] != nil || n.Payload["reactivated_by"] != "web-ui" {
		t.Fatalf("reactivated hint = %+v", n)
	}
	history, _ := n.Payload["history"].([]any)
	if len(history) != 1 {
		t.Fatalf("history = %v, want one entry", n.Payload["history"])
	}
	entry := history[0].(map[string]any)
	if entry["state"] != "consumed" || entry["consumed_by"] != "qa-alice" || entry["consume_note"] != "done" ||
		entry["reactivated_by"] != "web-ui" || entry["reason"] != "backups were never checked" {
		t.Fatalf("history entry = %v", entry)
	}

	if err := s.ConsumeHint(ctx, expID, id, "qa-bob", ""); err != nil {
		t.Fatalf("consume after reactivate: %v", err)
	}
	n = hintNode(t, s, id)
	if n.Payload["reactivate_reason"] != nil || n.Payload["consume_note"] != nil || len(n.Payload["history"].([]any)) != 1 {
		t.Fatalf("hint consumed again = %+v", n.Payload)
	}
}

func TestOverviewHidesExpiredHintsUntilReactivated(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "hint-expiry")
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	expired := addTestHint(t, s, expID, "stale", past)
	live := addTestHint(t, s, expID, "fresh", future)

	ids, active := overviewHintIDs(t, s, expID)
	if len(ids) != 1 || ids[0] != live || active != 1 {
		t.Fatalf("overview hints = %v (active %d), want only %d", ids, active, live)
	}

	if err := s.ReactivateHint(ctx, expID, expired, "web-ui", ""); err != nil {
		t.Fatalf("ReactivateHint expired: %v", err)
	}
	n := hintNode(t, s, expired)
	if n.Payload["expires_at"] != nil || n.Payload["reactivate_reason"] != nil {
		t.Fatalf("reactivated expired hint = %+v", n.Payload)
	}
	entry := n.Payload["history"].([]any)[0].(map[string]any)
	if entry["state"] != "active" || entry["expires_at"] != past {
		t.Fatalf("history entry = %v", entry)
	}
	if ids, _ := overviewHintIDs(t, s, expID); len(ids) != 2 {
		t.Fatalf("overview hints after reactivation = %v, want both", ids)
	}
}

func TestOverviewCapsHints(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	_, expID := testEngagement(t, s, "hint-cap")
	total := tools.MaxOverviewHints + 3
	var all []int64
	for i := range total {
		all = append(all, addTestHint(t, s, expID, fmt.Sprintf("hint %d", i), ""))
	}
	ids, active := overviewHintIDs(t, s, expID)
	if active != total {
		t.Errorf("hints_active = %d, want %d", active, total)
	}
	want := all[:tools.MaxOverviewHints]
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Errorf("overview hints = %v, want the oldest %v", ids, want)
	}

	ctx := context.Background()
	for _, id := range all[:2] {
		if err := s.ConsumeHint(ctx, expID, id, "qa-alice", ""); err != nil {
			t.Fatal(err)
		}
	}
	if ids, active := overviewHintIDs(t, s, expID); active != total-2 || fmt.Sprint(ids) != fmt.Sprint(all[2:tools.MaxOverviewHints+2]) {
		t.Errorf("after acking two: hints %v (active %d), want %v", ids, active, all[2:tools.MaxOverviewHints+2])
	}

	if err := s.ReactivateHint(ctx, expID, all[0], "web-ui", "redo"); err != nil {
		t.Fatal(err)
	}
	for _, id := range all[2 : total-1] {
		if err := s.ConsumeHint(ctx, expID, id, "qa-alice", ""); err != nil {
			t.Fatal(err)
		}
	}
	if ids, _ := overviewHintIDs(t, s, expID); fmt.Sprint(ids) != fmt.Sprint([]int64{all[total-1], all[0]}) {
		t.Errorf("reactivated hint queue = %v, want %d then the reactivated %d", ids, all[total-1], all[0])
	}
}

func TestConsumeHintConcurrent(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "hint-consume-race")
	id := addTestHint(t, s, expID, "race", "")

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.ConsumeHint(ctx, expID, id, fmt.Sprintf("agent-%d", i), "")
		}()
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, tools.ErrHintConsumed):
			t.Errorf("ConsumeHint: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d concurrent acks succeeded, want exactly 1", ok)
	}
}

func TestReactivateHintTwiceKeepsBothHistoryEntries(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "hint-reactivate-twice")
	id := addTestHint(t, s, expID, "check backups", "")
	for i, by := range []string{"qa-alice", "qa-bob"} {
		if err := s.ConsumeHint(ctx, expID, id, by, ""); err != nil {
			t.Fatal(err)
		}
		if err := s.ReactivateHint(ctx, expID, id, "web-ui", fmt.Sprintf("round %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	history, _ := hintNode(t, s, id).Payload["history"].([]any)
	if len(history) != 2 {
		t.Fatalf("history = %v, want two entries", history)
	}
	for i, by := range []string{"qa-alice", "qa-bob"} {
		e := history[i].(map[string]any)
		if e["consumed_by"] != by || e["reason"] != fmt.Sprintf("round %d", i) {
			t.Errorf("history[%d] = %v", i, e)
		}
	}
}

func TestListHintsFlagsExpired(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "hint-list")
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	expired := addTestHint(t, s, expID, "stale", past)
	live := addTestHint(t, s, expID, "fresh", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	used := addTestHint(t, s, expID, "used", past)
	if err := s.ConsumeHint(ctx, expID, used, "qa-alice", ""); err != nil {
		t.Fatal(err)
	}
	hints, err := s.ListHints(ctx, expID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]bool{}
	for _, h := range hints {
		got[h.ID] = h.Expired
	}
	if len(got) != 3 || !got[expired] || got[live] || got[used] {
		t.Fatalf("expired flags = %v, want only %d", got, expired)
	}
}
