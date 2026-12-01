package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/identity"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

type sentEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

func drainEvents(t *testing.T, ch <-chan []byte) []sentEvent {
	t.Helper()
	var out []sentEvent
	for {
		select {
		case msg := <-ch:
			var ev sentEvent
			if err := json.Unmarshal(msg, &ev); err != nil {
				t.Fatalf("decode event: %v", err)
			}
			out = append(out, ev)
		default:
			return out
		}
	}
}

func unownedChange(id int64, since, asOf time.Time) tools.TargetChange {
	return tools.TargetChange{
		ID: id, Target: "192.0.2.5", Resource: "/etc/sudoers", IntentID: 40 + id,
		Unowned: "claim_lapsed", UnownedSince: &since, AsOf: asOf,
	}
}

func TestCheckUnownedChangesAlertsOncePerCrossing(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	over := now.Add(-tools.UnownedChangeThreshold - time.Minute)
	under := now.Add(-tools.UnownedChangeThreshold + time.Minute)
	st := &mockStore{targetChanges: []tools.TargetChange{
		unownedChange(1, over, now),
		unownedChange(2, under, now),
		{ID: 3, Target: "192.0.2.6", Resource: "svc", AsOf: now},
	}}
	a := newTestAPI(st)
	ch, unsub := a.hub.Subscribe(globalTopic)
	defer unsub()
	ctx := context.Background()

	a.checkUnownedChanges(ctx, true)
	evs := drainEvents(t, ch)
	if len(evs) != 1 || evs[0].Type != EventChangeUnownedOverThreshold {
		t.Fatalf("first check sent %+v, want one alert", evs)
	}
	var got ChangeUnownedOverThreshold
	if err := json.Unmarshal(evs[0].Data, &got); err != nil {
		t.Fatal(err)
	}
	want := ChangeUnownedOverThreshold{
		ChangeID: 1, Target: "192.0.2.5", Resource: "/etc/sudoers", IntentID: 41, Unowned: "claim_lapsed",
		UnownedSince: over, ThresholdMinutes: int(tools.UnownedChangeThreshold.Minutes()),
	}
	if !got.UnownedSince.Equal(want.UnownedSince) {
		t.Errorf("unowned_since = %v, want %v", got.UnownedSince, want.UnownedSince)
	}
	got.UnownedSince = want.UnownedSince
	if got != want {
		t.Errorf("alert = %+v, want %+v", got, want)
	}

	a.checkUnownedChanges(ctx, true)
	if evs := drainEvents(t, ch); len(evs) != 0 {
		t.Fatalf("repeat check sent %+v, want nothing", evs)
	}

	st.targetChanges = nil
	a.checkUnownedChanges(ctx, true)
	st.targetChanges = []tools.TargetChange{unownedChange(1, over, now)}
	a.checkUnownedChanges(ctx, true)
	if evs := drainEvents(t, ch); len(evs) != 1 {
		t.Fatalf("crossing again after dropping out sent %+v, want one alert", evs)
	}

	later := now.Add(time.Hour)
	st.targetChanges = []tools.TargetChange{unownedChange(1, later.Add(-tools.UnownedChangeThreshold), later)}
	a.checkUnownedChanges(ctx, true)
	if evs := drainEvents(t, ch); len(evs) != 0 {
		t.Fatalf("a window start that moved while over sent %+v, want nothing", evs)
	}
}

func TestCheckUnownedChangesSeedsSilently(t *testing.T) {
	now := time.Now()
	over := now.Add(-tools.UnownedChangeThreshold - time.Minute)
	st := &mockStore{targetChanges: []tools.TargetChange{unownedChange(1, over, now)}}
	a := newTestAPI(st)
	ch, unsub := a.hub.Subscribe(globalTopic)
	defer unsub()
	ctx := context.Background()

	a.checkUnownedChanges(ctx, false)
	if evs := drainEvents(t, ch); len(evs) != 0 {
		t.Fatalf("seeding sent %+v, want nothing", evs)
	}
	st.targetChanges = append(st.targetChanges, unownedChange(2, over, now))
	a.checkUnownedChanges(ctx, true)
	evs := drainEvents(t, ch)
	if len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"change_id":2`) {
		t.Fatalf("after seeding sent %+v, want only change 2", evs)
	}
}

func TestRelayAlertForwardsOnlyKnownAlerts(t *testing.T) {
	a := newTestAPI(&mockStore{})
	ch, unsub := a.hub.Subscribe(globalTopic)
	defer unsub()

	raw, err := ClaimsReleased{Holder: "stdio-1", Count: 2, Reason: ReleaseSessionEnded}.Alert().Encode()
	if err != nil {
		t.Fatal(err)
	}
	a.RelayAlert(raw)
	for _, bad := range []string{
		`{"type":"refresh","data":{}}`,
		`not json`,
		`{"type":"claims_released","data":null}`,
		`{"type":"claims_released","data":{"holder":"x","count":0,"reason":"exited"}}`,
		`{"type":"change_unowned_over_threshold","data":{"change_id":1,"target":"t","resource":"r"}}`,
	} {
		a.RelayAlert(json.RawMessage(bad))
	}

	evs := drainEvents(t, ch)
	if len(evs) != 1 || evs[0].Type != EventClaimsReleased {
		t.Fatalf("relayed %+v, want only the claims_released alert", evs)
	}
	var got ClaimsReleased
	if err := json.Unmarshal(evs[0].Data, &got); err != nil {
		t.Fatal(err)
	}
	if got != (ClaimsReleased{Holder: "stdio-1", Count: 2, Reason: ReleaseSessionEnded}) {
		t.Errorf("relayed %+v", got)
	}
}

func TestRelayAlertRebuildsThePayload(t *testing.T) {
	a := newTestAPI(&mockStore{})
	ch, unsub := a.hub.Subscribe(globalTopic)
	defer unsub()

	a.RelayAlert(json.RawMessage(`{"type":"claims_released","extra":"\n\ndata: x","data":{"holder":"a\nb","count":1,"reason":"exited","other":1}}`))
	select {
	case msg := <-ch:
		if strings.ContainsAny(string(msg), "\n\r") {
			t.Errorf("relayed payload has a raw newline: %q", msg)
		}
		if strings.Contains(string(msg), "extra") || strings.Contains(string(msg), "other") {
			t.Errorf("relayed unknown fields: %s", msg)
		}
	default:
		t.Fatal("nothing relayed")
	}
}

func TestRunnerAlertsWhenItReleasesClaims(t *testing.T) {
	dataDir := t.TempDir()
	base, err := WriteMCPConfig(dataDir, "localhost:9400", "tok")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := identity.NewSigner(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub()
	ch, unsub := hub.Subscribe(globalTopic)
	defer unsub()
	r := NewRunner(writeFakeClaude(t, "exit 0\n"), base, dataDir, 2)
	r.SetIdentitySigner(signer)
	bindTestRunner(t, r, newTestChatStore(t), hub)
	r.SetClaimReleaser(func(context.Context, string) (int64, error) { return 3, nil })
	var published []Alert
	r.SetAlertPublisher(func(al Alert) { published = append(published, al) })

	r.releaseClaims("conv-1", ReleaseStuck)
	evs := drainEvents(t, ch)
	if len(evs) != 1 || evs[0].Type != EventClaimsReleased {
		t.Fatalf("sent %+v, want one claims_released alert", evs)
	}
	var got ClaimsReleased
	if err := json.Unmarshal(evs[0].Data, &got); err != nil {
		t.Fatal(err)
	}
	want := ClaimsReleased{Holder: "chat/conv-1", Count: 3, Reason: ReleaseStuck, ConversationID: "conv-1"}
	if got != want {
		t.Errorf("alert = %+v, want %+v", got, want)
	}
	if len(published) != 1 || published[0].Data != want {
		t.Errorf("published %+v, want the same alert", published)
	}

	r.SetClaimReleaser(func(context.Context, string) (int64, error) { return 0, nil })
	r.releaseClaims("conv-2", ReleaseExited)
	if evs := drainEvents(t, ch); len(evs) != 0 || len(published) != 1 {
		t.Errorf("releasing nothing sent %+v and published %d", evs, len(published))
	}
}
