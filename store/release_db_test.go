package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func TestReleaseIntentHandsBackWithNote(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	taskID, expID := testEngagement(t, s, "release-note")
	intent := addIntent(t, s, expID, "test the upload form")
	if _, err := s.ClaimIntent(ctx, intent, "sess-a", time.Hour); err != nil {
		t.Fatal(err)
	}
	change := recordOn(t, s, expID, intent, `C:\upload.conf`)
	cursor := overviewCursor(t, s, expID)

	if err := s.ReleaseIntent(ctx, expID, intent, "sess-a", "h-a", "jpg bypass works, php next"); err != nil {
		t.Fatalf("ReleaseIntent: %v", err)
	}
	if owner, exp := claimExpiry(t, s, intent); owner != "" || exp.Valid {
		t.Errorf("claim kept: owner %q until %v", owner, exp)
	}
	n, err := s.NodeDetail(ctx, intent)
	if err != nil {
		t.Fatal(err)
	}
	if n.State != "open" || n.Payload["resume_note"] != "jpg bypass works, php next" || n.Payload["released_by"] != "h-a" {
		t.Fatalf("released intent = %s %v", n.State, n.Payload)
	}
	releasedAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(n.Payload["released_at"]))
	if err != nil {
		t.Fatalf("released_at: %v", err)
	}
	history, _ := n.Payload["history"].([]any)
	if entry, _ := lastEntry(history); len(history) != 1 || entry["resume_note"] != "jpg bypass works, php next" || entry["released_by"] != "h-a" {
		t.Errorf("history = %v", history)
	}

	changes, err := s.ListChanges(ctx, expID, taskID, cursor, 100)
	if err != nil {
		t.Fatal(err)
	}
	got := changesByKind(changes)["intent"]
	if len(got) != 1 || got[0]["resume_note"] != "jpg bypass works, php next" || got[0]["state"] != "open" {
		t.Errorf("list_changes intents = %v, want the release", got)
	}
	ov, err := s.GraphOverview(ctx, expID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.OpenIntents) != 1 || ov.OpenIntents[0]["resume_note"] != "jpg bypass works, php next" {
		t.Errorf("open intents = %v", ov.OpenIntents)
	}

	c := changeByID(t, s, expID, change.ID)
	if c.Unowned != "intent_open" || c.UnownedSince == nil || !c.UnownedSince.Equal(releasedAt) {
		t.Errorf("after release: unowned %q since %v, want intent_open since %v", c.Unowned, c.UnownedSince, releasedAt)
	}
	time.Sleep(1500 * time.Millisecond)
	claim, err := s.ClaimIntent(ctx, intent, "sess-b", time.Hour)
	if err != nil || claim.TookOver || claim.PreviousOwner != "" {
		t.Fatalf("claim after release = %+v, %v", claim, err)
	}
	c = changeByID(t, s, expID, change.ID)
	if c.Unowned != "" || c.MaxUnownedSeconds < 1 || c.MaxUnownedSeconds > 60 {
		t.Errorf("after the next claim: unowned %q, max_unowned_seconds %d, want owned after a window from the release", c.Unowned, c.MaxUnownedSeconds)
	}
}

func TestReleaseIntentRefusesAllButTheHolder(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "release-refuse")
	_, otherExp := testEngagement(t, s, "release-refuse-other")
	held := addIntent(t, s, expID, "held")
	if _, err := s.ClaimIntent(ctx, held, "sess-a", time.Hour); err != nil {
		t.Fatal(err)
	}
	lapsed := addIntent(t, s, expID, "lapsed")
	if _, err := s.ClaimIntent(ctx, lapsed, "sess-a", time.Hour); err != nil {
		t.Fatal(err)
	}
	lapseClaim(t, s, lapsed, time.Minute)
	sub := addIntent(t, s, expID, "subdivided")
	if _, err := s.ClaimIntent(ctx, sub, "sess-a/owner:x", time.Hour); err != nil {
		t.Fatal(err)
	}
	open := addIntent(t, s, expID, "open")
	done := doneIntent(t, s, expID, "r")
	fact, err := s.AddFact(ctx, expID, 0, map[string]any{"text": "f"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		exp    int64
		id     int64
		holder string
		want   string
	}{
		{"other holder", expID, held, "sess-b", "is claimed by"},
		{"subdivided owner of the holder", expID, held, "sess-a/owner:x", "is claimed by"},
		{"parent of the subdivided holder", expID, sub, "sess-a", "is claimed by"},
		{"lapsed claim of another", expID, lapsed, "sess-b", "no claim of yours"},
		{"open intent", expID, open, "sess-a", `"open"`},
		{"done intent", expID, done, "sess-a", `"done"`},
	} {
		err := s.ReleaseIntent(ctx, tc.exp, tc.id, tc.holder, "h", "note")
		if !errors.Is(err, tools.ErrNotClaimHolder) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want ErrNotClaimHolder mentioning %s", tc.name, err, tc.want)
		}
	}
	if err := s.ReleaseIntent(ctx, otherExp, held, "sess-a", "h", "note"); !errors.Is(err, tools.ErrNodeNotFound) {
		t.Errorf("other engagement: err = %v, want ErrNodeNotFound", err)
	}
	if err := s.ReleaseIntent(ctx, expID, fact, "sess-a", "h", "note"); err == nil || !strings.Contains(err.Error(), "not an intent") {
		t.Errorf("fact: err = %v, want not an intent", err)
	}
	if owner, exp := claimExpiry(t, s, held); owner != "sess-a" || !exp.Time.After(time.Now()) {
		t.Errorf("refused releases changed the claim: %q until %v", owner, exp.Time)
	}
	if owner, _ := claimExpiry(t, s, sub); owner != "sess-a/owner:x" {
		t.Errorf("subdivided claim owner = %q after the parent's refused release", owner)
	}
	if n, _ := s.NodeDetail(ctx, lapsed); n.State != "running" || n.Payload["resume_note"] != nil {
		t.Errorf("lapsed intent = %s %v", n.State, n.Payload)
	}
}

func TestReleaseIntentOfALapsedOwnClaim(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "release-lapsed")
	intent := addIntent(t, s, expID, "slow work")
	if _, err := s.ClaimIntent(ctx, intent, "sess-a", time.Hour); err != nil {
		t.Fatal(err)
	}
	change := recordOn(t, s, expID, intent, `C:\slow.conf`)
	lapseClaim(t, s, intent, time.Minute)
	if _, err := s.ExecContext(ctx, `UPDATE exploration_nodes SET created_at = now() - interval '1 hour' WHERE id = $1`, intent); err != nil {
		t.Fatal(err)
	}
	_, expired := claimExpiry(t, s, intent)
	lapsedSince := changeByID(t, s, expID, change.ID).UnownedSince

	if err := s.ReleaseIntent(ctx, expID, intent, "sess-a", "h-a", "back after the lease"); err != nil {
		t.Fatalf("ReleaseIntent of a lapsed own claim: %v", err)
	}
	n, err := s.NodeDetail(ctx, intent)
	if err != nil {
		t.Fatal(err)
	}
	releasedAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(n.Payload["released_at"]))
	if n.State != "open" || n.Payload["resume_note"] != "back after the lease" || err != nil || !releasedAt.Equal(expired.Time) {
		t.Fatalf("released intent = %s %v, want released_at at the lapse %v", n.State, n.Payload, expired.Time)
	}
	c := changeByID(t, s, expID, change.ID)
	if c.Unowned != "intent_open" || c.UnownedSince == nil || lapsedSince == nil || !c.UnownedSince.Equal(*lapsedSince) {
		t.Errorf("unowned %q since %v, want one window since the lapse at %v", c.Unowned, c.UnownedSince, lapsedSince)
	}
}

func TestReleaseIntentKeepsAShortHistory(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "release-history")
	intent := doneIntent(t, s, expID, "first pass")
	if _, err := s.ReopenNode(ctx, expID, intent, "web-ui", "redo"); err != nil {
		t.Fatal(err)
	}
	for i := range maxReleaseHistory + 2 {
		if _, err := s.ClaimIntent(ctx, intent, "sess-a", time.Hour); err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseIntent(ctx, expID, intent, "sess-a", "h-a", fmt.Sprintf("note %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.NodeDetail(ctx, intent)
	if err != nil {
		t.Fatal(err)
	}
	history, _ := n.Payload["history"].([]any)
	if len(history) != maxReleaseHistory+1 {
		t.Fatalf("history has %d entries, want the reopen and %d releases: %v", len(history), maxReleaseHistory, history)
	}
	if first, _ := history[0].(map[string]any); first["reopened_by"] != "web-ui" || first["result"] != "first pass" {
		t.Errorf("reopen entry dropped: %v", history[0])
	}
	if second, _ := history[1].(map[string]any); second["resume_note"] != "note 2" {
		t.Errorf("oldest kept release = %v, want note 2", history[1])
	}
	if last, _ := lastEntry(history); last["resume_note"] != fmt.Sprintf("note %d", maxReleaseHistory+1) {
		t.Errorf("last release = %v", last)
	}
	if n.Payload["resume_note"] != fmt.Sprintf("note %d", maxReleaseHistory+1) || n.Payload["reopen_reason"] != "redo" {
		t.Errorf("payload = %v, want the latest note beside the reopen reason", n.Payload)
	}
}

func TestMalformedPayloadTimesReadAsMissing(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	_, expID := testEngagement(t, s, "bad-payload-times")
	intent := addIntent(t, s, expID, "imported")
	if _, err := s.ClaimIntent(ctx, intent, "sess-a", time.Hour); err != nil {
		t.Fatal(err)
	}
	change := recordOn(t, s, expID, intent, `C:\app.conf`)
	if _, err := s.ExecContext(ctx,
		`UPDATE exploration_nodes SET state = 'open', owner = NULL, claim_expires_at = NULL,
		     payload = payload || '{"closed_at": "yesterday-ish", "released_at": "not a time"}'::jsonb
		 WHERE id = $1`, intent); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GraphOverview(ctx, expID); err != nil {
		t.Fatalf("GraphOverview: %v", err)
	}
	c := changeByID(t, s, expID, change.ID)
	if c.Unowned != "intent_open" || c.UnownedSince == nil || !c.UnownedSince.Equal(c.RecordedAt) {
		t.Errorf("unowned %q since %v, want intent_open since the change was recorded at %v", c.Unowned, c.UnownedSince, c.RecordedAt)
	}
	if _, err := s.ClaimIntent(ctx, intent, "sess-b", time.Hour); err != nil {
		t.Fatalf("ClaimIntent: %v", err)
	}
}
