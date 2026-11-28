package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func addScope(t *testing.T, s *Store, taskID int64, kind, value, source string) bool {
	t.Helper()
	pending, err := s.AddTaskScope(context.Background(), taskID, kind, value, "test", source)
	if err != nil {
		t.Fatalf("AddTaskScope(%s %s): %v", kind, value, err)
	}
	return pending
}

func scopeEntry(t *testing.T, s *Store, taskID int64, value string) tools.ScopeEntry {
	t.Helper()
	entries, err := s.ListScopeEntries(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Value == value {
			return e
		}
	}
	t.Fatalf("no scope entry %q in %+v", value, entries)
	return tools.ScopeEntry{}
}

func TestAgentScopeWideningIsPending(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	taskID, _ := testEngagement(t, s, "scope-pending")

	if addScope(t, s, taskID, "root_domain", "pending-own.example", "agent") {
		t.Error("first host entry on an unrestricted task is pending, want enforced")
	}
	if !addScope(t, s, taskID, "root_domain", "pending-evil.example", "agent") {
		t.Error("agent entry widening a restricted task is enforced, want pending")
	}
	if addScope(t, s, taskID, "keyword", "pending keyword", "agent") {
		t.Error("keyword entry is pending, want enforced")
	}
	assertInScope(t, s, taskID, "www.pending-own.example", true)
	assertInScope(t, s, taskID, "www.pending-evil.example", false)

	rules, err := s.ListScopeRules(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if r.Value == "pending-evil.example" {
			t.Errorf("ListScopeRules includes the pending entry: %+v", rules)
		}
	}

	if !addScope(t, s, taskID, "root_domain", "pending-evil.example", "agent") {
		t.Error("re-adding a pending entry as an agent enforced it")
	}
	e := scopeEntry(t, s, taskID, "pending-evil.example")
	if !e.Pending || e.Table != "task" || e.Source != "agent" || e.Reason != "test" {
		t.Errorf("entry = %+v, want a pending agent task entry", e)
	}

	if err := s.ApproveScopeEntry(ctx, taskID+1000, "task", e.ID); !errors.Is(err, tools.ErrScopeEntryNotFound) {
		t.Errorf("approve under another task: err = %v, want ErrScopeEntryNotFound", err)
	}
	if err := s.ApproveScopeEntry(ctx, taskID, "task", e.ID); err != nil {
		t.Fatal(err)
	}
	assertInScope(t, s, taskID, "www.pending-evil.example", true)

	if addScope(t, s, taskID, "cidr", "10.91.0.0/16", "manual") {
		t.Error("manual entry is pending, want enforced")
	}
	assertInScope(t, s, taskID, "10.91.1.1", true)

	if !addScope(t, s, taskID, "ip", "10.92.0.1", "agent") {
		t.Fatal("agent ip entry is enforced, want pending")
	}
	if addScope(t, s, taskID, "ip", "10.92.0.1", "manual") {
		t.Error("operator re-adding a pending entry left it pending")
	}
	assertInScope(t, s, taskID, "10.92.0.1", true)

	ip := scopeEntry(t, s, taskID, "10.92.0.1/32")
	if err := s.DeleteScopeEntry(ctx, taskID, "task", ip.ID); err != nil {
		t.Fatal(err)
	}
	assertInScope(t, s, taskID, "10.92.0.1", false)
}

func TestAgentCompanyScopeWideningIsPending(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	taskID, _ := testEngagement(t, s, "company-scope-pending")
	suffix := time.Now().UnixNano()
	name := fmt.Sprintf("pending-co-%d", suffix)
	own := fmt.Sprintf("pending-co-%d.example", suffix)
	extra := fmt.Sprintf("pending-co-extra-%d.example", suffix)

	companyID, err := s.GetOrCreateCompany(ctx, name, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, pending, _, _, err := s.AddCompanyScope(ctx, companyID, []string{own}, "contract"); err != nil || pending != 0 {
		t.Fatalf("lines for an unlinked company: pending=%d err=%v, want 0 pending", pending, err)
	}
	if addScope(t, s, taskID, "company", name, "agent") {
		t.Fatal("first company entry is pending, want enforced")
	}
	assertInScope(t, s, taskID, "www."+own, true)

	added, pending, _, _, err := s.AddCompanyScope(ctx, companyID, []string{extra, "10.93.0.0/16", "pending keyword"}, "found later")
	if err != nil || added != 3 || pending != 2 {
		t.Fatalf("lines for an enforced company: added=%d pending=%d err=%v, want 3 added, 2 pending", added, pending, err)
	}
	assertInScope(t, s, taskID, "www."+extra, false)
	assertInScope(t, s, taskID, "10.93.0.1", false)

	e := scopeEntry(t, s, taskID, extra)
	if !e.Pending || e.Table != "company" || e.Company != name {
		t.Fatalf("entry = %+v, want a pending company line of %s", e, name)
	}
	if err := s.ApproveScopeEntry(ctx, taskID, "company", e.ID); err != nil {
		t.Fatal(err)
	}
	assertInScope(t, s, taskID, "www."+extra, true)

	otherTask, _ := testEngagement(t, s, "company-scope-pending-other")
	cidr := scopeEntry(t, s, taskID, "10.93.0.0/16")
	if err := s.DeleteScopeEntry(ctx, otherTask, "company", cidr.ID); !errors.Is(err, tools.ErrScopeEntryNotFound) {
		t.Errorf("delete through a task that does not name the company: err = %v, want ErrScopeEntryNotFound", err)
	}

	second := fmt.Sprintf("pending-co2-%d", suffix)
	addScopedCompany(t, s, second, fmt.Sprintf("pending-co2-%d.example", suffix))
	if !addScope(t, s, taskID, "company", second, "agent") {
		t.Fatal("agent company entry on a restricted task is enforced, want pending")
	}
	assertInScope(t, s, taskID, fmt.Sprintf("www.pending-co2-%d.example", suffix), false)
	if e := scopeEntry(t, s, taskID, fmt.Sprintf("pending-co2-%d.example", suffix)); e.Pending {
		t.Errorf("line of a pending company entry = %+v, want listed as not pending itself", e)
	}
}

func TestImportIntoEnforcedCompanyIsPending(t *testing.T) {
	t.Parallel()
	s := testDB(t)
	ctx := context.Background()
	taskID, _ := testEngagement(t, s, "import-company-pending")
	suffix := time.Now().UnixNano()
	name := fmt.Sprintf("import-pending-co-%d", suffix)
	own := fmt.Sprintf("import-pending-%d.example", suffix)
	evil := fmt.Sprintf("import-evil-%d.example", suffix)
	addScopedCompany(t, s, name, own)
	addScope(t, s, taskID, "company", name, "manual")

	data := &tools.EngagementExport{
		Version: 1,
		Goal:    "imported",
		Companies: []map[string]any{{
			"id": float64(1), "name": name,
			"scope": []any{map[string]any{"kind": "domain", "value": evil, "raw": evil}},
		}},
	}
	if _, _, err := s.ImportEngagementData(ctx, data); err != nil {
		t.Fatalf("ImportEngagementData: %v", err)
	}
	assertInScope(t, s, taskID, "www."+evil, false)
	if e := scopeEntry(t, s, taskID, evil); !e.Pending {
		t.Errorf("imported line = %+v, want pending", e)
	}
}
