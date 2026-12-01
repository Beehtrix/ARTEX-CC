package tools

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"
)

type leaseMockStore struct {
	mockStore
	leases    []ClaimLease
	changes   []TargetChange
	gotIDs    []int64
	gotHost   string
	callCount int
}

func (m *leaseMockStore) IntentLeases(_ context.Context, _ int64, ids []int64, host string) ([]ClaimLease, error) {
	m.gotIDs, m.gotHost = ids, host
	m.callCount++
	return m.leases, nil
}

func (m *leaseMockStore) ListTargetChanges(_ context.Context, _ int64, _ bool) ([]TargetChange, error) {
	return m.changes, nil
}

func runLeaseStatus(t *testing.T, m Store, ctx context.Context, in string) (Result, map[string]any) {
	t.Helper()
	r, err := makeLeaseStatus(m, 1).Run(ctx, json.RawMessage(in))
	if err != nil {
		t.Fatal(err)
	}
	if r.IsError {
		return r, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(r.Content), &out); err != nil {
		t.Fatalf("decode %q: %v", r.Content, err)
	}
	return r, out
}

func TestLeaseStatusRequiresInput(t *testing.T) {
	t.Parallel()
	m := &leaseMockStore{}
	r, _ := runLeaseStatus(t, m, context.Background(), `{"host":"  "}`)
	if !r.IsError || m.callCount != 0 {
		t.Fatalf("empty input = %+v after %d store calls, want an error", r, m.callCount)
	}
}

func TestLeaseStatusReportsHoldersAndHostChanges(t *testing.T) {
	t.Parallel()
	soon := time.Now().Add(10 * time.Minute)
	past := time.Now().Add(-time.Minute)
	m := &leaseMockStore{
		leases: []ClaimLease{
			{IntentID: 3, State: "running", Summary: "mine", Owner: "stdio-a", ExpiresAt: &soon, Remaining: 10 * time.Minute, OnHost: true},
			{IntentID: 4, State: "running", Summary: "theirs", Owner: "stdio-b", ExpiresAt: &soon, Remaining: 90 * time.Second, OnHost: true},
			{IntentID: 5, State: "running", Owner: "stdio-c", ExpiresAt: &past, Remaining: -time.Minute, OnHost: true},
			{IntentID: 6, State: "done"},
		},
		changes: []TargetChange{
			{ID: 1, Target: "App.Example.TEST.", Resource: "/etc/x", Kind: "modify", IntentID: 4},
			{ID: 2, Target: "other.example.test", Resource: "/etc/y", Kind: "modify", IntentID: 6},
			{ID: 3, Target: "other.example.test", Resource: "/etc/z", Kind: "modify", IntentID: 9},
		},
	}
	ctx := WithSessionID(context.Background(), "stdio-a")
	_, out := runLeaseStatus(t, m, ctx, `{"intent_ids":[6,7],"host":" app.example.test "}`)
	if out == nil {
		t.Fatal("lease_status failed")
	}
	if !slices.Equal(m.gotIDs, []int64{6, 7}) || m.gotHost != "app.example.test" {
		t.Errorf("store got ids %v host %q", m.gotIDs, m.gotHost)
	}
	if out["you"] != OwnerLabel("stdio-a") {
		t.Errorf("you = %v, want %s", out["you"], OwnerLabel("stdio-a"))
	}

	leases := out["leases"].([]any)
	if len(leases) != 4 {
		t.Fatalf("leases = %v", leases)
	}
	mine, theirs, lapsed, done := leases[0].(map[string]any), leases[1].(map[string]any), leases[2].(map[string]any), leases[3].(map[string]any)
	if mine["yours"] != true || mine["live"] != true || mine["seconds_remaining"] != float64(600) {
		t.Errorf("own lease = %v", mine)
	}
	if theirs["yours"] != false || theirs["live"] != true || theirs["holder"] != OwnerLabel("stdio-b") || theirs["seconds_remaining"] != float64(90) {
		t.Errorf("other lease = %v", theirs)
	}
	if lapsed["live"] != false || lapsed["seconds_remaining"] != float64(0) {
		t.Errorf("lapsed lease = %v", lapsed)
	}
	if _, ok := done["holder"]; ok {
		t.Errorf("finished intent carries a holder: %v", done)
	}
	if nf := out["not_found"].([]any); len(nf) != 1 || nf[0] != float64(7) {
		t.Errorf("not_found = %v, want [7]", nf)
	}
	if out["advice"] == nil {
		t.Error("no advice while another holder has a live claim")
	}

	var got []float64
	for _, c := range out["unrestored_target_changes"].([]any) {
		got = append(got, c.(map[string]any)["id"].(float64))
	}
	if !slices.Equal(got, []float64{1, 2}) {
		t.Errorf("unrestored changes = %v, want the host's and intent 6's", got)
	}
}

func TestLeaseStatusWithoutOwner(t *testing.T) {
	t.Parallel()
	soon := time.Now().Add(time.Minute)
	m := &leaseMockStore{leases: []ClaimLease{{IntentID: 3, State: "running", Owner: "stdio-b", ExpiresAt: &soon, Remaining: time.Minute}}}
	_, out := runLeaseStatus(t, m, context.Background(), `{"intent_ids":[3]}`)
	if out == nil || out["claims_error"] == nil || out["you"] != nil {
		t.Fatalf("out = %v, want claims_error and no you", out)
	}
	l := out["leases"].([]any)[0].(map[string]any)
	if l["yours"] != false || l["live"] != true {
		t.Errorf("lease = %v", l)
	}
	if _, ok := l["on_host"]; ok {
		t.Errorf("on_host set without a host: %v", l)
	}
}
