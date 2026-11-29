package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Wrap-up levels. soft asks agents to finish and stop; hard also refuses
// new intents and claims.
const (
	WrapupNone = "none"
	WrapupSoft = "soft"
	WrapupHard = "hard"
)

// Wrap-up windows name what drove a state: a usage-limit window, a spend or
// budget figure, or a request (manual). Each engagement keeps one row per
// window.
const (
	WindowFiveHour = "five_hour"
	WindowSevenDay = "seven_day"
	WindowSpend    = "spend"
	WindowBudget   = "budget"
	WindowManual   = "manual"
)

var (
	WrapupLevels  = []string{WrapupNone, WrapupSoft, WrapupHard}
	WrapupWindows = []string{WindowFiveHour, WindowSevenDay, WindowSpend, WindowBudget, WindowManual}
)

const (
	MaxWrapupReason = 500
	MaxWrapupSource = 100
)

// RecentWrapup is how long after a wrap-up ends graph_overview still shows
// it as last_wrapup.
const RecentWrapup = 24 * time.Hour

// AgentWrapupTTL is how long a wrap-up an agent requested lasts, so a
// spurious request cannot stop a hands-free loop for good. Operator
// requests last until cleared.
const AgentWrapupTTL = 2 * time.Hour

// WrapupStaleAfter ends an automatic state that has no resets_at once its
// source has sent nothing for this long. It also bounds how long an
// operator's clear of such a window suppresses its source.
const WrapupStaleAfter = 30 * time.Minute

// WrapupSignal sets or, with Level none, clears wrap-up state. Window manual
// is a request from a person or agent (ByAgent); any other window is an
// automatic source and touches only its own window's row. Utilization is a
// fraction from 0 to 1.
type WrapupSignal struct {
	Level       string
	Reason      string
	Source      string
	Window      string
	ByAgent     bool
	Utilization *float64
	ResetsAt    *time.Time
}

// WrapupRow is one window's stored state. ExpiresAt ends it without a
// clear: resets_at or WrapupStaleAfter after the last signal for an
// automatic window, AgentWrapupTTL for an agent's request, and for an
// operator's request its resets_at, or never without one.
type WrapupRow struct {
	ID              int64      `json:"-"`
	Window          string     `json:"window"`
	Level           string     `json:"level"`
	Reason          string     `json:"reason,omitempty"`
	Source          string     `json:"source,omitempty"`
	ByAgent         bool       `json:"by_agent,omitempty"`
	Utilization     *float64   `json:"utilization,omitempty"`
	ResetsAt        *time.Time `json:"resets_at,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	SetAt           *time.Time `json:"set_at,omitempty"`
	SignaledAt      *time.Time `json:"signaled_at,omitempty"`
	ClearedAt       *time.Time `json:"cleared_at,omitempty"`
	ClearedBy       string     `json:"cleared_by,omitempty"`
	LastLevel       string     `json:"last_level,omitempty"`
	SuppressedUntil *time.Time `json:"suppressed_until,omitempty"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty"`
}

// WrapupRows is an engagement's rows with the database clock they were read
// at, which every expiry and cutoff is measured against.
type WrapupRows struct {
	Rows []WrapupRow
	Now  time.Time
}

// ActiveAt reports whether the row is set and not expired at now.
func (r WrapupRow) ActiveAt(now time.Time) bool {
	return (r.Level == WrapupSoft || r.Level == WrapupHard) && (r.ExpiresAt == nil || r.ExpiresAt.After(now))
}

// Counts reports whether the row drives the effective state: active, and
// manual or with automatic wrap-up on.
func (r WrapupRow) Counts(now time.Time) bool {
	return r.ActiveAt(now) && (r.Window == WindowManual || WrapupAutomatic)
}

func levelRank(level string) int {
	switch level {
	case WrapupHard:
		return 2
	case WrapupSoft:
		return 1
	}
	return 0
}

// Wrapup is the effective state: the highest level among the rows that
// count, described by the row that set it, with every counting row in
// Windows. Last describes the most recent state that ended within
// RecentWrapup, when none counts.
type Wrapup struct {
	Level       string      `json:"level"`
	Reason      string      `json:"reason,omitempty"`
	Window      string      `json:"window,omitempty"`
	Source      string      `json:"source,omitempty"`
	Utilization *float64    `json:"utilization,omitempty"`
	ResetsAt    *time.Time  `json:"resets_at,omitempty"`
	ExpiresAt   *time.Time  `json:"expires_at,omitempty"`
	SetAt       *time.Time  `json:"set_at,omitempty"`
	Windows     []WrapupRow `json:"windows,omitempty"`
	Last        *LastWrapup `json:"last,omitempty"`
}

// LastWrapup is a state that was cleared or expired.
type LastWrapup struct {
	Level   string     `json:"level"`
	Reason  string     `json:"reason"`
	Window  string     `json:"window"`
	Source  string     `json:"source,omitempty"`
	SetAt   *time.Time `json:"set_at,omitempty"`
	EndedAt *time.Time `json:"ended_at,omitempty"`
	EndedBy string     `json:"ended_by,omitempty"`
}

// Active reports whether agents should be wrapping up.
func (w *Wrapup) Active() bool {
	return w != nil && (w.Level == WrapupSoft || w.Level == WrapupHard)
}

// WrapupAutomatic is false under ARTEX_WRAPUP=off: automatic signals are
// refused and automatic rows do not count, while manual requests still
// work. It is per process: every serve, and any other process that sends
// signals (such as a CLI), must read ARTEX_WRAPUP with ParseWrapupSetting.
var WrapupAutomatic = true

var (
	// ErrWrapupDisabled is returned for an automatic signal while
	// WrapupAutomatic is off.
	ErrWrapupDisabled = errors.New("automatic wrap-up is off (ARTEX_WRAPUP=off); only manual requests apply")
	// ErrInvalidWrapup wraps every validation failure of a WrapupSignal.
	ErrInvalidWrapup = errors.New("invalid wrap-up signal")
	// ErrWrapupNotYours is returned when an agent tries to clear a wrap-up
	// an operator or an automatic source set.
	ErrWrapupNotYours = errors.New("agents can clear only a wrap-up an agent requested")
)

// ParseWrapupSetting reads ARTEX_WRAPUP: empty, on or a true boolean keeps
// automatic wrap-up on; off or a false boolean turns it off.
func ParseWrapupSetting(v string) (bool, error) {
	switch s := strings.ToLower(strings.TrimSpace(v)); s {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	default:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return false, fmt.Errorf("ARTEX_WRAPUP=%q is not on or off", v)
		}
		return b, nil
	}
}

// Validate checks the signal and trims its text fields.
func (s *WrapupSignal) Validate() error {
	s.Reason = strings.TrimSpace(s.Reason)
	s.Source = strings.TrimSpace(s.Source)
	switch {
	case !slices.Contains(WrapupLevels, s.Level):
		return fmt.Errorf("%w: level must be one of %s", ErrInvalidWrapup, strings.Join(WrapupLevels, ", "))
	case !slices.Contains(WrapupWindows, s.Window):
		return fmt.Errorf("%w: window must be one of %s", ErrInvalidWrapup, strings.Join(WrapupWindows, ", "))
	case s.ByAgent && s.Window != WindowManual:
		return fmt.Errorf("%w: an agent's request uses window manual", ErrInvalidWrapup)
	case s.Level != WrapupNone && s.Reason == "":
		return fmt.Errorf("%w: reason is required", ErrInvalidWrapup)
	case utf8.RuneCountInString(s.Reason) > MaxWrapupReason:
		return fmt.Errorf("%w: reason is longer than %d characters", ErrInvalidWrapup, MaxWrapupReason)
	case utf8.RuneCountInString(s.Source) > MaxWrapupSource:
		return fmt.Errorf("%w: source is longer than %d characters", ErrInvalidWrapup, MaxWrapupSource)
	case s.Utilization != nil && (math.IsNaN(*s.Utilization) || *s.Utilization < 0 || *s.Utilization > 1):
		return fmt.Errorf("%w: utilization must be a fraction from 0 to 1", ErrInvalidWrapup)
	}
	return nil
}

// SignalWrapup is the one way to change wrap-up state, for manual requests
// and for signal sources alike (runner rate-limit events, a statusline CLI,
// a spend budget). See PlanWrapup for the rules. A source outside the web
// UI's process should then publish a store change (store.PublishChange,
// tool "wrapup_signal") so the UI refreshes.
func SignalWrapup(ctx context.Context, store Store, explorationID int64, sig WrapupSignal) (*Wrapup, error) {
	if err := sig.Validate(); err != nil {
		return nil, err
	}
	if sig.Window != WindowManual && !WrapupAutomatic {
		return nil, ErrWrapupDisabled
	}
	rows, err := store.SetWrapup(ctx, explorationID, sig)
	if err != nil {
		return nil, err
	}
	return ResolveWrapup(rows), nil
}

// CurrentWrapup is the wrap-up state agents act on.
func CurrentWrapup(ctx context.Context, store Store, explorationID int64) (*Wrapup, error) {
	rows, err := store.GetWrapup(ctx, explorationID)
	if err != nil {
		return nil, err
	}
	return ResolveWrapup(rows), nil
}

// PlanWrapup applies sig to an engagement's rows at the database time now
// and returns the rows to write; none when the signal changes nothing.
//
//   - An automatic signal touches only its window's row, so one window can
//     never lower another. It is ignored while an operator's clear
//     suppresses its window.
//   - An automatic clear ends only its window.
//   - An operator's clear ends every active row and suppresses each
//     automatic window until its resets_at, or WrapupStaleAfter.
//   - An agent's clear ends the rows agents requested, and is refused with
//     ErrWrapupNotYours while any other row counts.
//   - An agent's request never lowers an active manual state: on an
//     operator's state it can only raise the level, and the state stays the
//     operator's.
//   - Repeating the active level of a window refreshes its fields without
//     bumping updated_at, so list_changes reports real changes only.
//   - A row past its expiry is set afresh, with a new set_at.
func PlanWrapup(rows []WrapupRow, sig WrapupSignal, now time.Time) ([]WrapupRow, error) {
	manual := sig.Window == WindowManual
	if sig.Level == WrapupNone {
		return planClear(rows, sig, now, manual)
	}

	var cur WrapupRow
	exists := false
	for _, r := range rows {
		if r.Window == sig.Window {
			cur, exists = r, true
		}
	}
	if !exists {
		cur = WrapupRow{Window: sig.Window, Level: WrapupNone}
	}
	active := exists && cur.ActiveAt(now)
	if !manual && cur.SuppressedUntil != nil && cur.SuppressedUntil.After(now) {
		return nil, nil
	}

	level := sig.Level
	if manual && sig.ByAgent && active {
		if levelRank(level) < levelRank(cur.Level) {
			level = cur.Level
		}
		if !cur.ByAgent {
			if level == cur.Level {
				return nil, nil
			}
			next := cur
			next.Level, next.UpdatedAt = level, &now
			return []WrapupRow{next}, nil
		}
	}

	next := cur
	next.Level, next.Reason, next.Source, next.ByAgent = level, sig.Reason, sig.Source, sig.ByAgent
	next.Utilization, next.ResetsAt = sig.Utilization, sig.ResetsAt
	next.SignaledAt = &now
	next.ExpiresAt = wrapupExpiry(sig, now)
	next.SuppressedUntil = nil
	if active && cur.Level == level {
		return []WrapupRow{next}, nil
	}
	if !active {
		next.SetAt = &now
	}
	next.ClearedAt, next.ClearedBy, next.LastLevel = nil, "", ""
	next.UpdatedAt = &now
	return []WrapupRow{next}, nil
}

func planClear(rows []WrapupRow, sig WrapupSignal, now time.Time, manual bool) ([]WrapupRow, error) {
	var out []WrapupRow
	for _, r := range rows {
		switch {
		case !r.ActiveAt(now):
			continue
		case !manual:
			if r.Window != sig.Window {
				continue
			}
		case sig.ByAgent:
			if !r.Counts(now) {
				continue
			}
			if !r.ByAgent {
				return nil, fmt.Errorf("%w: the %s wrap-up was set by %s; ask the operator to clear it", ErrWrapupNotYours, r.Window, r.Source)
			}
		}
		next := r
		next.LastLevel, next.Level = r.Level, WrapupNone
		next.ClearedAt, next.ClearedBy, next.UpdatedAt = &now, sig.Source, &now
		if manual && !sig.ByAgent && r.Window != WindowManual {
			until := now.Add(WrapupStaleAfter)
			if r.ResetsAt != nil && r.ResetsAt.After(now) {
				until = *r.ResetsAt
			}
			next.SuppressedUntil = &until
		}
		out = append(out, next)
	}
	return out, nil
}

func wrapupExpiry(sig WrapupSignal, now time.Time) *time.Time {
	var at time.Time
	switch {
	case sig.Window == WindowManual && sig.ByAgent:
		at = now.Add(AgentWrapupTTL)
	case sig.Window == WindowManual && sig.ResetsAt == nil:
		return nil
	case sig.ResetsAt != nil:
		at = *sig.ResetsAt
	default:
		at = now.Add(WrapupStaleAfter)
	}
	return &at
}

// ResolveWrapup computes the effective state from the rows at their
// database time.
func ResolveWrapup(rows *WrapupRows) *Wrapup {
	w := &Wrapup{Level: WrapupNone}
	if rows == nil {
		return w
	}
	now := rows.Now
	var best *WrapupRow
	for i := range rows.Rows {
		r := rows.Rows[i]
		if !r.Counts(now) {
			continue
		}
		w.Windows = append(w.Windows, r)
		if best == nil || levelRank(r.Level) > levelRank(best.Level) ||
			(levelRank(r.Level) == levelRank(best.Level) && r.Window == WindowManual && best.Window != WindowManual) {
			best = &rows.Rows[i]
		}
	}
	if best != nil {
		w.Level, w.Reason, w.Window, w.Source = best.Level, best.Reason, best.Window, best.Source
		w.Utilization, w.ResetsAt, w.ExpiresAt, w.SetAt = best.Utilization, best.ResetsAt, best.ExpiresAt, best.SetAt
		return w
	}
	for _, r := range rows.Rows {
		if r.Window != WindowManual && !WrapupAutomatic {
			continue
		}
		last := LastWrapup{Reason: r.Reason, Window: r.Window, Source: r.Source, SetAt: r.SetAt}
		switch {
		case r.Level == WrapupNone && r.LastLevel != "" && r.ClearedAt != nil:
			last.Level, last.EndedAt, last.EndedBy = r.LastLevel, r.ClearedAt, r.ClearedBy
		case r.Level != WrapupNone && r.ExpiresAt != nil:
			last.Level, last.EndedAt, last.EndedBy = r.Level, r.ExpiresAt, "expired"
		default:
			continue
		}
		if now.Sub(*last.EndedAt) > RecentWrapup || (w.Last != nil && !last.EndedAt.After(*w.Last.EndedAt)) {
			continue
		}
		w.Last = &last
	}
	return w
}

// WrapupChecklist is what an agent does once wrap-up starts, in order.
var WrapupChecklist = []string{
	"stop starting work: no new intents or claims",
	"persist what you learned: record_fact, report_finding, record_coverage",
	"restore every target change and call record_target_restore, or say why not",
	"end each intent you hold: complete_intent, cancel_intent, or release_intent with a resume note",
	"log_activity with action wrapup: what was saved and what is left",
	"stop",
}

// WrapupNotice is appended to every tool result while wrap-up is active.
// It is constant per level and short, since it repeats on every call.
func WrapupNotice(level string) string {
	head := "ARTEX WRAP-UP (soft)"
	if level == WrapupHard {
		head = "ARTEX WRAP-UP (hard, new intents refused)"
	}
	return head + ": stop starting work; persist facts, findings and coverage; restore target changes or say why not; " +
		"complete_intent, cancel_intent or release_intent (with a resume note) each intent you hold; log_activity action wrapup; then stop."
}

// WrapupNoticeMark starts every wrap-up notice, so transcript readers can
// tell it from the tool's own result.
const WrapupNoticeMark = "ARTEX WRAP-UP"

// WrapupRefusal is what start_intent and add_intent return at hard.
const WrapupRefusal = "refused: this engagement is wrapping up (hard), so no new intents or claims, and no claim renewals either; " +
	"recording results against an intent you hold still keeps your claim. " +
	"Follow the wrap-up checklist: persist results, restore target changes, complete, cancel or release the intents you hold, log_activity action wrapup, then stop."

// refuseAtHard returns the refusal when the engagement is at hard. A failed
// read does not block work.
func refuseAtHard(ctx context.Context, store Store, explorationID int64) (Result, bool) {
	w, err := CurrentWrapup(ctx, store, explorationID)
	if err != nil || w.Level != WrapupHard {
		return Result{}, false
	}
	return errResult(WrapupRefusal), true
}

// WrapupView is the wrap-up block of graph_overview.
type WrapupView struct {
	Level       string      `json:"level"`
	Reason      string      `json:"reason"`
	Window      string      `json:"window"`
	Utilization *float64    `json:"utilization,omitempty"`
	ResetsAt    *time.Time  `json:"resets_at,omitempty"`
	ExpiresAt   *time.Time  `json:"expires_at,omitempty"`
	SetAt       *time.Time  `json:"set_at,omitempty"`
	Windows     []WrapupRow `json:"windows"`
	Checklist   []string    `json:"checklist"`
}

// WrapupViews splits the effective state into graph_overview's wrapup
// block, set while active, and last_wrapup.
func WrapupViews(w *Wrapup) (*WrapupView, *LastWrapup) {
	if !w.Active() {
		if w == nil {
			return nil, nil
		}
		return nil, w.Last
	}
	return &WrapupView{
		Level:       w.Level,
		Reason:      w.Reason,
		Window:      w.Window,
		Utilization: w.Utilization,
		ResetsAt:    w.ResetsAt,
		ExpiresAt:   w.ExpiresAt,
		SetAt:       w.SetAt,
		Windows:     w.Windows,
		Checklist:   WrapupChecklist,
	}, nil
}
