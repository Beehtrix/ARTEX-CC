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

// Wrap-up windows name what drove the state: a usage-limit window, a spend
// or budget figure, or a person (manual).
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

// RecentWrapup is how long after a clear graph_overview still shows
// last_wrapup.
const RecentWrapup = 24 * time.Hour

// WrapupSignal sets or, with Level none, clears an engagement's wrap-up
// state. Window manual marks a person's request; any other window is an
// automatic source.
type WrapupSignal struct {
	Level       string
	Reason      string
	Source      string
	Window      string
	Utilization *float64
	ResetsAt    *time.Time
}

// Wrapup is an engagement's wrap-up state. After a clear, Level is none and
// LastLevel, Reason, Window and SetAt describe what was cleared.
type Wrapup struct {
	Level       string     `json:"level"`
	Reason      string     `json:"reason,omitempty"`
	Source      string     `json:"source,omitempty"`
	Window      string     `json:"window,omitempty"`
	Utilization *float64   `json:"utilization,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	SetAt       *time.Time `json:"set_at,omitempty"`
	ClearedAt   *time.Time `json:"cleared_at,omitempty"`
	ClearedBy   string     `json:"cleared_by,omitempty"`
	LastLevel   string     `json:"last_level,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
}

// Active reports whether agents should be wrapping up.
func (w *Wrapup) Active() bool {
	return w != nil && (w.Level == WrapupSoft || w.Level == WrapupHard)
}

// Manual reports whether a person set the state, which automatic sources
// leave alone.
func (w *Wrapup) Manual() bool { return w != nil && w.Window == WindowManual }

// WrapupAutomatic is false under ARTEX_WRAPUP=off: automatic signals are
// refused and stored automatic state reads as none, while manual requests
// still work.
var WrapupAutomatic = true

// ErrWrapupDisabled is returned for an automatic signal while
// WrapupAutomatic is off.
var ErrWrapupDisabled = errors.New("automatic wrap-up is off (ARTEX_WRAPUP=off); only manual requests apply")

// ErrInvalidWrapup wraps every validation failure of a WrapupSignal.
var ErrInvalidWrapup = errors.New("invalid wrap-up signal")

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
	case s.Level != WrapupNone && s.Reason == "":
		return fmt.Errorf("%w: reason is required", ErrInvalidWrapup)
	case utf8.RuneCountInString(s.Reason) > MaxWrapupReason:
		return fmt.Errorf("%w: reason is longer than %d characters", ErrInvalidWrapup, MaxWrapupReason)
	case utf8.RuneCountInString(s.Source) > MaxWrapupSource:
		return fmt.Errorf("%w: source is longer than %d characters", ErrInvalidWrapup, MaxWrapupSource)
	case s.Utilization != nil && (math.IsNaN(*s.Utilization) || math.IsInf(*s.Utilization, 0) || *s.Utilization < 0):
		return fmt.Errorf("%w: utilization must be a finite number of at least 0", ErrInvalidWrapup)
	}
	return nil
}

// SignalWrapup is the one way to change an engagement's wrap-up state, for
// manual triggers and for signal sources alike (runner rate-limit events,
// artex-cc wrapup signal, a spend budget). A source passes its window, its
// latest utilization and resets_at, and the level it computed; Level none
// clears. While a manual state is active, automatic signals leave it as it
// is, so only a manual clear ends a manual wrap-up. Repeating the same
// level, window and reason refreshes utilization and resets_at without
// counting as a change in list_changes. A source outside the web UI's
// process should then publish a store change (store.PublishChange, tool
// "wrapup_signal") so the UI refreshes.
func SignalWrapup(ctx context.Context, store Store, explorationID int64, sig WrapupSignal) (*Wrapup, error) {
	if err := sig.Validate(); err != nil {
		return nil, err
	}
	if sig.Window != WindowManual && !WrapupAutomatic {
		return nil, ErrWrapupDisabled
	}
	w, err := store.SetWrapup(ctx, explorationID, sig)
	if err != nil {
		return nil, err
	}
	return EffectiveWrapup(w, time.Now()), nil
}

// CurrentWrapup is the wrap-up state agents act on.
func CurrentWrapup(ctx context.Context, store Store, explorationID int64) (*Wrapup, error) {
	w, err := store.GetWrapup(ctx, explorationID)
	if err != nil {
		return nil, err
	}
	return EffectiveWrapup(w, time.Now()), nil
}

// EffectiveWrapup reads an active automatic state as none while automatic
// wrap-up is off or once its resets_at has passed, so a source that stops
// reporting cannot leave agents wrapping up forever.
func EffectiveWrapup(w *Wrapup, now time.Time) *Wrapup {
	if w == nil {
		return &Wrapup{Level: WrapupNone}
	}
	if !w.Active() || w.Manual() {
		return w
	}
	if !WrapupAutomatic {
		return &Wrapup{Level: WrapupNone}
	}
	if w.ResetsAt == nil || w.ResetsAt.After(now) {
		return w
	}
	out := *w
	out.LastLevel = w.Level
	out.Level = WrapupNone
	out.ClearedAt = w.ResetsAt
	out.ClearedBy = "resets_at"
	return &out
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

// WrapupRefusal is what start_intent and add_intent return at hard.
const WrapupRefusal = "refused: this engagement is wrapping up (hard), so no new intents or claims. " +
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
	Level       string     `json:"level"`
	Reason      string     `json:"reason"`
	Window      string     `json:"window"`
	Utilization *float64   `json:"utilization,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	SetAt       *time.Time `json:"set_at,omitempty"`
	Checklist   []string   `json:"checklist"`
}

// LastWrapupView is the last_wrapup block of graph_overview.
type LastWrapupView struct {
	Level     string     `json:"level"`
	Reason    string     `json:"reason"`
	Window    string     `json:"window"`
	SetAt     *time.Time `json:"set_at,omitempty"`
	ClearedAt *time.Time `json:"cleared_at,omitempty"`
	ClearedBy string     `json:"cleared_by,omitempty"`
}

// WrapupViews splits a state into graph_overview's wrapup block, set while
// active, and last_wrapup, set within RecentWrapup of a clear.
func WrapupViews(w *Wrapup, now time.Time) (*WrapupView, *LastWrapupView) {
	if w.Active() {
		return &WrapupView{
			Level:       w.Level,
			Reason:      w.Reason,
			Window:      w.Window,
			Utilization: w.Utilization,
			ResetsAt:    w.ResetsAt,
			SetAt:       w.SetAt,
			Checklist:   WrapupChecklist,
		}, nil
	}
	if w == nil || w.LastLevel == "" {
		return nil, nil
	}
	if w.ClearedAt != nil && now.Sub(*w.ClearedAt) > RecentWrapup {
		return nil, nil
	}
	return nil, &LastWrapupView{
		Level:     w.LastLevel,
		Reason:    w.Reason,
		Window:    w.Window,
		SetAt:     w.SetAt,
		ClearedAt: w.ClearedAt,
		ClearedBy: w.ClearedBy,
	}
}
