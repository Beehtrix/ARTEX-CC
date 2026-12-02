package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

type TaskScope struct {
	ID          int64     `json:"id"`
	TaskID      int64     `json:"task_id"`
	Kind        string    `json:"kind"`
	CompanyID   *int64    `json:"company_id,omitempty"`
	CompanyName string    `json:"company_name,omitempty"`
	Domain      string    `json:"domain,omitempty"`
	Net         string    `json:"net,omitempty"`
	Value       string    `json:"value,omitempty"`
	Source      string    `json:"source"`
	Reason      string    `json:"reason,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// taskScopeRestrictedSQL is true when task $1 already enforces a host scope.
const taskScopeRestrictedSQL = `
	EXISTS (SELECT 1 FROM task_scope WHERE task_id = $1 AND NOT pending
		AND kind IN ('company','root_domain','subdomain','ip','cidr'))
	OR EXISTS (SELECT 1 FROM tasks WHERE id = $1 AND company_id IS NOT NULL)`

// companyScopeEnforcedSQL is true when company $1's host lines are part of
// some task's enforced scope.
const companyScopeEnforcedSQL = `
	EXISTS (SELECT 1 FROM task_scope WHERE company_id = $1 AND kind = 'company' AND NOT pending)
	OR EXISTS (SELECT 1 FROM tasks WHERE company_id = $1)`

// localIPv4 is the private, CGNAT and loopback space, where a /8 still names
// one organization's network or one machine.
var localIPv4 = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
}

// checkDomainBreadth refuses a domain rule that names a public suffix ("com",
// "co.uk", "*.com", "github.io", "*.np"), which would put every domain under it
// in scope. A single-label name that is not a listed suffix, such as a lab host
// "juiceshop", is fine, and so is home.arpa, which is reserved for home and lab
// networks (RFC 8375). An IP address is not a suffix of anything.
func checkDomainBreadth(domain string) error {
	base := strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(domain), "."), "*.")
	if _, err := netip.ParseAddr(base); err == nil || base == "home.arpa" {
		return nil
	}
	if a, err := idna.Lookup.ToASCII(base); err == nil {
		base = a
	}
	suffix, icann := publicsuffix.PublicSuffix(base)
	if suffix == base && (icann || strings.Contains(suffix, ".")) {
		return fmt.Errorf("%s is a public suffix, which would put every domain under it in scope; scope a registrable domain such as example.%s instead", domain, base)
	}
	// Suffixes listed only through wildcard rules ("*.np", "*.kawasaki.jp")
	// report icann=false for the base itself, but every child is a suffix.
	if child := "x." + base; publicSuffixOf(child) == child {
		return fmt.Errorf("%s is a public suffix, which would put every domain under it in scope", domain)
	}
	return nil
}

// checkDomainRule validates a domain scope entry being added: an IP address
// belongs in an ip or cidr entry, and the domain must not be a public suffix.
func checkDomainRule(domain string) error {
	if _, err := netip.ParseAddr(strings.TrimPrefix(domain, "*.")); err == nil {
		return fmt.Errorf("%s is an IP address; add it as an ip or cidr entry instead", domain)
	}
	return checkDomainBreadth(domain)
}

func publicSuffixOf(domain string) string {
	s, _ := publicsuffix.PublicSuffix(domain)
	return s
}

// checkPrefixBreadth refuses a network that covers a large share of the
// internet. IPv4 needs /16 or narrower, except private, CGNAT and loopback
// space where /8 is fine; IPv6 needs /32 or narrower. IPv4-mapped prefixes are judged as
// the IPv4 range they match.
func checkPrefixBreadth(p netip.Prefix) error {
	p = p.Masked()
	addr, bits := p.Addr(), p.Bits()
	if addr.Is4In6() {
		addr, bits = addr.Unmap(), bits-96
	}
	if addr.Is4() {
		if bits >= 16 {
			return nil
		}
		if bits >= 8 {
			for _, q := range localIPv4 {
				if bits >= q.Bits() && q.Contains(addr) {
					return nil
				}
			}
		}
		return fmt.Errorf("%s is too broad for scope: public IPv4 ranges need /16 or narrower, so split a larger allocation into /16 rules", p)
	}
	if bits < 32 {
		return fmt.Errorf("%s is too broad for scope (IPv6 needs /32 or narrower)", p)
	}
	return nil
}

// AddTaskScope records a scope entry and reports whether it is pending. An
// agent entry that would widen a task already restricted to a host scope is
// pending: listed for the operator to approve, but not enforced, unless the
// agent scope auto-approve opt-in is on, which enforces it at once and marks
// it auto_approved. Entries from other sources take effect at once and
// approve a matching pending one.
func (s *Store) AddTaskScope(ctx context.Context, taskID int64, kind, value, reason, source string) (bool, error) {
	if source == "" {
		source = "agent"
	}
	ts := TaskScope{TaskID: taskID, Kind: kind, Source: source, Reason: reason}
	if taskID <= 0 {
		return false, fmt.Errorf("task_id is required")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return false, fmt.Errorf("value must not be empty")
	}

	switch kind {
	case "company":
		var companyID int64
		if id, err := strconv.ParseInt(value, 10, 64); err == nil {
			err = s.QueryRowContext(ctx, `SELECT id FROM companies WHERE id = $1`, id).Scan(&companyID)
			if err == sql.ErrNoRows {
				return false, fmt.Errorf("company not found: %s", value)
			} else if err != nil {
				return false, err
			}
		} else {
			nkey := companyNKey(value)
			err := s.QueryRowContext(ctx, `SELECT id FROM companies WHERE nkey = $1`, nkey).Scan(&companyID)
			if err == sql.ErrNoRows {
				return false, fmt.Errorf("company not found: %s", value)
			} else if err != nil {
				return false, err
			}
		}
		ts.CompanyID = &companyID
	case "root_domain":
		d := DomainKey(stripHostPort(value))
		root, _ := RootDomain(d)
		if root == "" {
			root = d
		}
		if root == "" || strings.Contains(d, "*") {
			return false, fmt.Errorf("invalid root domain: %s", value)
		}
		if err := checkDomainRule(root); err != nil {
			return false, err
		}
		ts.Domain = root
	case "subdomain":
		d := DomainKey(stripHostPort(value))
		if base := strings.TrimPrefix(d, "*."); base == "" || strings.Contains(base, "*") {
			return false, fmt.Errorf("invalid subdomain: %s", value)
		}
		if err := checkDomainRule(d); err != nil {
			return false, err
		}
		ts.Domain = d
	case "ip":
		cidr := ipToHostCIDR(stripHostPort(value))
		if cidr == "" {
			return false, fmt.Errorf("invalid IP address: %s", value)
		}
		ts.Net = cidr
		ts.Kind = "ip"
	case "cidr":
		p, err := netip.ParsePrefix(strings.TrimSpace(value))
		if err != nil {
			return false, fmt.Errorf("invalid CIDR: %s", value)
		}
		if err := checkPrefixBreadth(p); err != nil {
			return false, err
		}
		ts.Net = strings.TrimSpace(value)
	case "icp", "keyword":
		ts.Value = value
	default:
		return false, fmt.Errorf("unknown scope kind: %s", kind)
	}

	var domainVal, netVal, companyVal, valueVal any
	if ts.Domain != "" {
		domainVal = ts.Domain
	}
	if ts.Net != "" {
		netVal = ts.Net
	}
	if ts.CompanyID != nil && *ts.CompanyID > 0 {
		companyVal = *ts.CompanyID
	}
	if ts.Value != "" {
		valueVal = ts.Value
	}

	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id = $1 FOR NO KEY UPDATE`, taskID).Scan(&taskID); err == sql.ErrNoRows {
		return false, fmt.Errorf("task %d not found", taskID)
	} else if err != nil {
		return false, err
	}
	pending, autoApproved := false, false
	if source == "agent" && ts.Kind != "icp" && ts.Kind != "keyword" {
		if err := tx.QueryRowContext(ctx, `SELECT `+taskScopeRestrictedSQL, taskID).Scan(&pending); err != nil {
			return false, err
		}
		if pending && s.agentScopeAutoApprove {
			pending, autoApproved = false, true
		}
	}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO task_scope (task_id, kind, company_id, domain, net, value, source, reason, pending, auto_approved)
		VALUES ($1, $2, $3, $4, $5::cidr, $6, $7, NULLIF($8, ''), $9, $10)
		ON CONFLICT (task_id, kind, COALESCE(domain,''), COALESCE(net::text,''), COALESCE(company_id,0), COALESCE(value,''))
		DO UPDATE SET pending = task_scope.pending AND EXCLUDED.pending,
			auto_approved = EXCLUDED.source = 'agent'
				AND (task_scope.auto_approved OR (task_scope.pending AND EXCLUDED.auto_approved)),
			updated_at = CASE WHEN task_scope.pending AND NOT EXCLUDED.pending THEN now() ELSE task_scope.updated_at END
		RETURNING pending`,
		taskID, ts.Kind, companyVal, domainVal, netVal, valueVal, ts.Source, ts.Reason, pending, autoApproved,
	).Scan(&pending); err != nil {
		return false, err
	}
	return pending, tx.Commit()
}

func (s *Store) ListTaskScope(ctx context.Context, taskID int64) ([]int64, error) {
	rows, err := s.QueryContext(ctx, `SELECT id FROM task_scope WHERE task_id = $1 ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// scopeCompanyIDsSQL selects the companies whose company_scope applies to task
// $1: every task_scope company entry plus the task's own company_id.
const scopeCompanyIDsSQL = `
	SELECT company_id FROM task_scope WHERE task_id = $1 AND kind = 'company' AND NOT pending
	UNION SELECT company_id FROM tasks WHERE id = $1 AND company_id IS NOT NULL`

// ListScopeRules returns the task's own scope entries followed by the scope of
// every company the task covers, the same sources IsInScope consults. A stored
// rule too broad to enforce comes back with kind "refused" and the reason.
func (s *Store) ListScopeRules(ctx context.Context, taskID int64) ([]tools.ScopeRule, error) {
	rows, err := s.QueryContext(ctx, `
		SELECT kind, value, reason FROM (
			SELECT 0 AS src, ts.id, ts.kind,
				COALESCE(ts.domain, ts.net::text, ts.value, c.name, '') AS value,
				COALESCE(ts.reason, '') AS reason
			FROM task_scope ts LEFT JOIN companies c ON c.id = ts.company_id
			WHERE ts.task_id = $1 AND NOT ts.pending
			UNION ALL
			SELECT 1, cs.id, cs.kind,
				COALESCE(cs.domain, cs.net::text, cs.value, cs.raw),
				COALESCE(cs.reason, '')
			FROM company_scope cs
			WHERE NOT cs.pending AND cs.company_id IN (`+scopeCompanyIDsSQL+`)
		) r ORDER BY src, id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []tools.ScopeRule{}
	for rows.Next() {
		var r tools.ScopeRule
		if err := rows.Scan(&r.Kind, &r.Value, &r.Reason); err != nil {
			return nil, err
		}
		if err := scopeRuleBreadth(r.Kind, r.Value); err != nil {
			// Kept as a rule that matches nothing rather than dropped, so a
			// scope made only of refused rules never reads as empty, which
			// plugins following the server would take as "allow everything".
			skipBroadRule(r.Value, err)
			r.Kind, r.Reason = "refused", err.Error()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// scopeRuleBreadth applies the breadth checks to a stored rule's kind and value.
func scopeRuleBreadth(kind, value string) error {
	switch kind {
	case "root_domain", "subdomain", "domain":
		return checkDomainBreadth(value)
	case "ip", "cidr":
		if p, err := netip.ParsePrefix(value); err == nil {
			return checkPrefixBreadth(p)
		}
	}
	return nil
}

// taskCompaniesSQL selects every company task $1 names, including in pending
// entries, so the operator sees the lines an approval would bring in.
const taskCompaniesSQL = `
	SELECT company_id FROM task_scope WHERE task_id = $1 AND kind = 'company'
	UNION SELECT company_id FROM tasks WHERE id = $1 AND company_id IS NOT NULL`

// ListScopeEntries returns the task's scope entries and the scope lines of
// the companies it names, pending ones included. Entries too broad to enforce
// carry the reason in Ignored.
func (s *Store) ListScopeEntries(ctx context.Context, taskID int64) ([]tools.ScopeEntry, error) {
	rows, err := s.QueryContext(ctx, `
		SELECT ts.id, 'task' AS tbl, ts.kind,
			COALESCE(ts.domain, ts.net::text, ts.value, c.name, ''),
			COALESCE(c.name, ''), ts.source, COALESCE(ts.reason, ''), ts.pending, ts.auto_approved, ts.created_at
		FROM task_scope ts LEFT JOIN companies c ON c.id = ts.company_id
		WHERE ts.task_id = $1
		UNION ALL
		SELECT cs.id, 'company', cs.kind,
			COALESCE(cs.domain, cs.net::text, cs.value, cs.raw),
			c.name, 'agent', COALESCE(cs.reason, ''), cs.pending, cs.auto_approved, cs.created_at
		FROM company_scope cs JOIN companies c ON c.id = cs.company_id
		WHERE cs.company_id IN (`+taskCompaniesSQL+`)
		ORDER BY tbl DESC, id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []tools.ScopeEntry{}
	for rows.Next() {
		var e tools.ScopeEntry
		if err := rows.Scan(&e.ID, &e.Table, &e.Kind, &e.Value, &e.Company, &e.Source, &e.Reason, &e.Pending, &e.AutoApproved, &e.CreatedAt); err != nil {
			return nil, err
		}
		if err := scopeRuleBreadth(e.Kind, e.Value); err != nil {
			e.Ignored = err.Error()
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ApproveScopeEntry enforces a pending entry of the task's scope or of a
// company the task names.
func (s *Store) ApproveScopeEntry(ctx context.Context, taskID int64, table string, id int64) error {
	var q string
	switch table {
	case "task":
		q = `UPDATE task_scope SET pending = false, updated_at = now() WHERE task_id = $1 AND id = $2`
	case "company":
		q = `UPDATE company_scope SET pending = false, updated_at = now() WHERE id = $2 AND company_id IN (` + taskCompaniesSQL + `)`
	default:
		return fmt.Errorf("unknown scope table: %s", table)
	}
	return scopeRowAffected(s.ExecContext(ctx, q, taskID, id))
}

// DeleteScopeEntry removes an entry of the task's scope or of a company the
// task names; for a pending entry this is how the operator declines it.
func (s *Store) DeleteScopeEntry(ctx context.Context, taskID int64, table string, id int64) error {
	var q string
	switch table {
	case "task":
		q = `DELETE FROM task_scope WHERE task_id = $1 AND id = $2`
	case "company":
		q = `DELETE FROM company_scope WHERE id = $2 AND company_id IN (` + taskCompaniesSQL + `)`
	default:
		return fmt.Errorf("unknown scope table: %s", table)
	}
	return scopeRowAffected(s.ExecContext(ctx, q, taskID, id))
}

func scopeRowAffected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return tools.ErrScopeEntryNotFound
	}
	return nil
}

func (s *Store) DeleteTaskScope(id, taskID int64) error {
	res, err := s.Exec(`DELETE FROM task_scope WHERE id = $1 AND task_id = $2`, id, taskID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("scope entry not found")
	}
	return nil
}

func stripHostPort(v string) string {
	v = strings.TrimSpace(v)
	if host, _, err := net.SplitHostPort(v); err == nil {
		return host
	}
	return v
}

func ipToHostCIDR(ip string) string {
	ip = strings.TrimSpace(ip)
	p := net.ParseIP(ip)
	if p == nil {
		return ""
	}
	if p.To4() != nil {
		return ip + "/32"
	}
	return ip + "/128"
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Store) IsInScope(ctx context.Context, taskID int64, target string) (bool, string, string, error) {
	res, err := s.CheckScope(ctx, taskID, []string{target})
	if err != nil {
		return false, "", "", err
	}
	return res[0].InScope, res[0].Reason, res[0].Rule, nil
}

// CheckScope answers IsInScope for each target, loading the task's rules
// once for all of them.
func (s *Store) CheckScope(ctx context.Context, taskID int64, targets []string) ([]tools.ScopeCheck, error) {
	hosts := make([]string, len(targets))
	parsed := false
	for i, t := range targets {
		hosts[i] = extractScopeTarget(t)
		parsed = parsed || hosts[i] != ""
	}
	var rules []scopeCheckRule
	if taskID > 0 && parsed {
		taskRules, err := s.loadTaskScopeRules(ctx, taskID)
		if err != nil {
			return nil, err
		}
		rules = append(rules, taskRules...)

		companyRules, err := s.loadCompanyScopeRules(ctx, taskID)
		if err != nil {
			return nil, err
		}
		rules = append(rules, companyRules...)
	}

	var unscoped []string
	unscopedLoaded := false
	out := make([]tools.ScopeCheck, len(targets))
	for i, host := range hosts {
		if host == "" {
			out[i] = tools.ScopeCheck{Reason: "could not parse target"}
			continue
		}
		if c, ok := matchScopeRules(host, rules); ok {
			out[i] = c
			continue
		}
		if taskID > 0 && !unscopedLoaded {
			var err error
			if unscoped, err = s.companiesWithoutHostScope(ctx, taskID); err != nil {
				return nil, err
			}
			unscopedLoaded = true
		}
		out[i] = unmatchedScope(rules, unscoped)
	}
	return out, nil
}

func matchScopeRules(host string, rules []scopeCheckRule) (tools.ScopeCheck, bool) {
	ip := net.ParseIP(host)
	for _, r := range rules {
		if ip != nil && r.net != nil {
			if r.net.Contains(ip) {
				return tools.ScopeCheck{InScope: true, Reason: "IP matches CIDR rule", Rule: r.raw}, true
			}
			continue
		}
		if ip == nil && r.domain != "" && matchesDomain(host, r.domain) {
			return tools.ScopeCheck{InScope: true, Reason: "domain matches scope rule", Rule: r.raw}, true
		}
	}
	return tools.ScopeCheck{}, false
}

// unmatchedScope is the answer for a target no rule matches, given the
// task's companies without an enforceable rule.
func unmatchedScope(rules []scopeCheckRule, unscoped []string) tools.ScopeCheck {
	if len(unscoped) > 0 {
		return tools.ScopeCheck{Reason: fmt.Sprintf("target does not match any scope rule; company %s has no domain/IP/CIDR scope, add it with add_company_scope", strings.Join(unscoped, ", "))}
	}
	if len(rules) == 0 {
		return tools.ScopeCheck{InScope: true, Reason: "no scope rules defined (permissive default)"}
	}
	var skipped []string
	for _, r := range rules {
		if r.tooBroad {
			skipped = append(skipped, r.raw)
		}
	}
	if len(skipped) > 0 {
		return tools.ScopeCheck{Reason: "target does not match any scope rule; skipped too-broad rules: " + strings.Join(skipped, ", ")}
	}
	return tools.ScopeCheck{Reason: "target does not match any scope rule"}
}

// tooBroadTaskScopeIDs returns the task's enforced scope entries that fail the
// breadth checks, so queries that join task_scope directly can leave them out.
func (s *Store) tooBroadTaskScopeIDs(ctx context.Context, taskID int64) (string, error) {
	rows, err := s.QueryContext(ctx, `
		SELECT id, kind, COALESCE(domain,''), COALESCE(net::text,'')
		FROM task_scope WHERE task_id = $1 AND NOT pending`, taskID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id int64
		var kind, domain, netStr string
		if err := rows.Scan(&id, &kind, &domain, &netStr); err != nil {
			return "", err
		}
		if r := parseScopeCheckRule(kind, domain, netStr); r != nil && r.tooBroad {
			ids = append(ids, strconv.FormatInt(id, 10))
		}
	}
	return "{" + strings.Join(ids, ",") + "}", rows.Err()
}

type scopeCheckRule struct {
	domain string
	net    *net.IPNet
	raw    string
	// tooBroad marks a stored rule that fails the breadth checks, for example
	// one brought in by an engagement import or saved before they existed. It
	// never matches, but still counts as a rule so the task does not fall back
	// to the permissive default.
	tooBroad bool
}

func (s *Store) loadTaskScopeRules(ctx context.Context, taskID int64) ([]scopeCheckRule, error) {
	rows, err := s.QueryContext(ctx, `
		SELECT kind, COALESCE(domain,''), COALESCE(net::text,'')
		FROM task_scope WHERE task_id = $1 AND NOT pending`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scopeCheckRule
	for rows.Next() {
		var kind, domain, netStr string
		if err := rows.Scan(&kind, &domain, &netStr); err != nil {
			return nil, err
		}
		r := parseScopeCheckRule(kind, domain, netStr)
		if r != nil {
			out = append(out, *r)
		}
	}
	return out, rows.Err()
}

func (s *Store) loadCompanyScopeRules(ctx context.Context, taskID int64) ([]scopeCheckRule, error) {
	rows, err := s.QueryContext(ctx, `
		SELECT kind, COALESCE(domain,''), COALESCE(net::text,'')
		FROM company_scope WHERE NOT pending AND company_id IN (`+scopeCompanyIDsSQL+`)`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scopeCheckRule
	for rows.Next() {
		var kind, domain, netStr string
		if err := rows.Scan(&kind, &domain, &netStr); err != nil {
			return nil, err
		}
		r := parseScopeCheckRule(kind, domain, netStr)
		if r != nil {
			out = append(out, *r)
		}
	}
	return out, rows.Err()
}

// companiesWithoutHostScope names the task's companies that contribute no
// enforceable rule, so IsInScope fails closed instead of treating them as absent.
func (s *Store) companiesWithoutHostScope(ctx context.Context, taskID int64) ([]string, error) {
	rows, err := s.QueryContext(ctx, `
		SELECT c.name FROM companies c
		WHERE c.id IN (`+scopeCompanyIDsSQL+`)
		  AND NOT EXISTS (
			SELECT 1 FROM company_scope cs
			WHERE cs.company_id = c.id AND NOT cs.pending AND cs.kind IN ('domain','ip','cidr'))
		ORDER BY c.name`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func parseScopeCheckRule(kind, domain, netStr string) *scopeCheckRule {
	switch kind {
	case "root_domain", "subdomain", "domain":
		if domain != "" {
			if err := checkDomainBreadth(domain); err != nil {
				return skipBroadRule(domain, err)
			}
			return &scopeCheckRule{domain: domain, raw: domain}
		}
	case "ip", "cidr":
		if netStr != "" {
			p, err := netip.ParsePrefix(netStr)
			if err != nil {
				return nil
			}
			if err := checkPrefixBreadth(p); err != nil {
				return skipBroadRule(netStr, err)
			}
			if _, n, err := net.ParseCIDR(netStr); err == nil {
				return &scopeCheckRule{net: n, raw: netStr}
			}
		}
	}
	return nil
}

var warnedBroadRules sync.Map

func skipBroadRule(raw string, err error) *scopeCheckRule {
	if _, seen := warnedBroadRules.LoadOrStore(raw, true); !seen {
		slog.Warn("skipping stored scope rule", "rule", raw, "err", err)
	}
	return &scopeCheckRule{raw: raw, tooBroad: true}
}

func matchesDomain(target, rule string) bool {
	target = strings.ToLower(target)
	rule = strings.ToLower(rule)
	if base, ok := strings.CutPrefix(rule, "*."); ok {
		return strings.HasSuffix(target, "."+base)
	}
	if target == rule {
		return true
	}
	return strings.HasSuffix(target, "."+rule)
}

func extractScopeTarget(target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	if strings.Contains(target, "://") {
		if u, err := url.Parse(target); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	host, _, err := net.SplitHostPort(target)
	if err == nil {
		return strings.ToLower(host)
	}
	return strings.ToLower(target)
}
