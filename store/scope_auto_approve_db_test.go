package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func autoApproveStore(s *Store) *Store {
	c := *s
	c.agentScopeAutoApprove = true
	return &c
}

func TestAgentScopeAutoApprove(t *testing.T) {
	t.Parallel()
	shared := testDB(t)
	s := autoApproveStore(shared)
	ctx := context.Background()
	taskID, expID := testEngagement(t, s, "scope-auto-approve")
	start := overviewCursor(t, s, expID)

	addScope(t, s, taskID, "root_domain", "auto-own.example", "agent")
	if e := scopeEntry(t, s, taskID, "auto-own.example"); e.AutoApproved {
		t.Errorf("first host entry = %+v, want not auto_approved: it needed no approval", e)
	}
	if addScope(t, s, taskID, "root_domain", "auto-wide.example", "agent") {
		t.Fatal("agent widening under auto-approve is pending, want enforced")
	}
	assertInScope(t, s, taskID, "www.auto-wide.example", true)
	if e := scopeEntry(t, s, taskID, "auto-wide.example"); e.Pending || !e.AutoApproved || e.Source != "agent" {
		t.Errorf("entry = %+v, want an enforced, auto_approved agent entry", e)
	}

	if addScope(t, s, taskID, "cidr", "10.94.0.0/16", "manual") {
		t.Fatal("manual entry is pending")
	}
	if e := scopeEntry(t, s, taskID, "10.94.0.0/16"); e.AutoApproved {
		t.Errorf("manual entry = %+v, want not auto_approved", e)
	}

	if !addScope(t, shared, taskID, "ip", "10.95.0.1", "agent") {
		t.Fatal("agent widening without the opt-in is enforced, want pending")
	}
	if addScope(t, s, taskID, "ip", "10.95.0.1", "agent") {
		t.Error("re-adding a pending entry under auto-approve left it pending")
	}
	if e := scopeEntry(t, s, taskID, "10.95.0.1/32"); e.Pending || !e.AutoApproved {
		t.Errorf("entry = %+v, want enforced and auto_approved", e)
	}
	addScope(t, shared, taskID, "ip", "10.95.0.1", "agent")
	if e := scopeEntry(t, s, taskID, "10.95.0.1/32"); e.Pending || !e.AutoApproved {
		t.Errorf("agent re-add without the opt-in changed the entry to %+v", e)
	}
	addScope(t, s, taskID, "ip", "10.95.0.1", "manual")
	if e := scopeEntry(t, s, taskID, "10.95.0.1/32"); e.AutoApproved {
		t.Errorf("operator re-add = %+v, want the auto_approved mark cleared", e)
	}

	changes, err := s.ListChanges(ctx, expID, taskID, start, 100)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range changesByKind(changes)["scope"] {
		if c["value"] == "auto-wide.example" {
			found = true
			if c["source"] != "agent" || c["auto_approved"] != true || c["pending"] != false {
				t.Errorf("list_changes scope entry = %v, want source agent, auto_approved, not pending", c)
			}
		}
	}
	if !found {
		t.Errorf("list_changes has no scope entry for auto-wide.example: %v", changesByKind(changes)["scope"])
	}
}

func TestAgentCompanyScopeAutoApprove(t *testing.T) {
	t.Parallel()
	s := autoApproveStore(testDB(t))
	ctx := context.Background()
	taskID, expID := testEngagement(t, s, "company-scope-auto-approve")
	suffix := time.Now().UnixNano()
	name := fmt.Sprintf("auto-co-%d", suffix)
	extra := fmt.Sprintf("auto-co-extra-%d.example", suffix)
	addScopedCompany(t, s, name, fmt.Sprintf("auto-co-%d.example", suffix))
	addScope(t, s, taskID, "company", name, "manual")
	start := overviewCursor(t, s, expID)

	companyID, err := s.GetOrCreateCompany(ctx, name, "")
	if err != nil {
		t.Fatal(err)
	}
	added, pending, _, _, err := s.AddCompanyScope(ctx, companyID, []string{extra}, "found later")
	if err != nil || added != 1 || pending != 0 {
		t.Fatalf("added=%d pending=%d err=%v, want 1 added, 0 pending", added, pending, err)
	}
	assertInScope(t, s, taskID, "www."+extra, true)
	e := scopeEntry(t, s, taskID, extra)
	if e.Pending || !e.AutoApproved || e.Source != "agent" {
		t.Errorf("line = %+v, want an enforced, auto_approved agent line", e)
	}

	changes, err := s.ListChanges(ctx, expID, taskID, start, 100)
	if err != nil {
		t.Fatal(err)
	}
	lines := changesByKind(changes)["company_scope"]
	if len(lines) != 1 || lines[0]["value"] != extra || lines[0]["auto_approved"] != true || lines[0]["company"] != name {
		t.Errorf("list_changes company_scope = %v, want one auto_approved line %s of %s", lines, extra, name)
	}
}

func TestImportIntoEnforcedCompanyAutoApprove(t *testing.T) {
	t.Parallel()
	s := autoApproveStore(testDB(t))
	ctx := context.Background()
	taskID, _ := testEngagement(t, s, "import-company-auto-approve")
	suffix := time.Now().UnixNano()
	name := fmt.Sprintf("import-auto-co-%d", suffix)
	extra := fmt.Sprintf("import-auto-%d.example", suffix)
	held := fmt.Sprintf("import-held-%d.example", suffix)
	addScopedCompany(t, s, name, fmt.Sprintf("import-auto-own-%d.example", suffix))
	addScope(t, s, taskID, "company", name, "manual")

	data := &tools.EngagementExport{
		Version: 1,
		Goal:    "imported",
		Companies: []map[string]any{{
			"id": float64(1), "name": name,
			"scope": []any{
				map[string]any{"kind": "domain", "value": extra, "raw": extra},
				map[string]any{"kind": "domain", "value": held, "raw": held, "pending": true},
			},
		}},
	}
	if _, _, err := s.ImportEngagementData(ctx, data); err != nil {
		t.Fatalf("ImportEngagementData: %v", err)
	}
	assertInScope(t, s, taskID, "www."+extra, true)
	if e := scopeEntry(t, s, taskID, extra); !e.AutoApproved || e.Pending {
		t.Errorf("imported line = %+v, want enforced and auto_approved", e)
	}
	if e := scopeEntry(t, s, taskID, held); !e.Pending || e.AutoApproved {
		t.Errorf("line exported as pending = %+v, want still pending", e)
	}
}
