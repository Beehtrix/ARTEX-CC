package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

const (
	wrapupSource = "web runner"
	// wrapupNearReset is how close a window's reset must be for the runner
	// only to pause new claims instead of winding conversations down.
	wrapupNearReset   = 10 * time.Minute
	wrapupTickEvery   = 10 * time.Second
	wrapupSignalTO    = 5 * time.Second
	wrapupResumeDelay = time.Minute
	shutdownPoll      = 250 * time.Millisecond
)

// budgetRefresh re-sends an unchanged budget level well inside
// tools.WrapupStaleAfter, since a budget row has no resets_at.
const budgetRefresh = tools.WrapupStaleAfter / 6

var runnerWindows = []string{tools.WindowFiveHour, tools.WindowSevenDay, tools.WindowBudget}

type windowState struct {
	level string
	pause bool
	at    time.Time
}

type convCalls struct {
	last     time.Time
	inflight int
}

// runnerWrapup is the runner's side of wrap-up: the level it last signaled
// per window, the conversations it messaged this episode, and when each
// conversation last called an ARTEX tool.
type runnerWrapup struct {
	store         tools.Store
	explorationID int64
	changed       func(level string)

	mu        sync.Mutex
	windows   map[string]windowState
	spend     float64
	spendRead bool
	spendAt   time.Time
	messaged  map[string]bool
	hardSince time.Time
	stopping  map[string]bool
	resumeAt  map[string]time.Time
	retries   map[string]int
	// shutdownRow is set while the manual hard StopAll signaled is in force.
	shutdownRow bool
	// decided is set when the operator chose to wrap up after a hold, so
	// later sessions this episode wrap up without asking again.
	decided bool
	// holding marks conversations between holdAtStart and the end of hold.
	holding map[string]bool

	callsMu sync.Mutex
	calls   map[string]*convCalls
}

// SetWrapup lets the runner set the engagement's wrap-up state from its
// conversations' rate limits and spend, and act on it. changed gets the effective level after
// the runner changes a window's level.
func (r *Runner) SetWrapup(store tools.Store, explorationID int64, changed func(level string)) {
	r.wrapup = &runnerWrapup{
		store:         store,
		explorationID: explorationID,
		changed:       changed,
		windows:       map[string]windowState{},
		messaged:      map[string]bool{},
		stopping:      map[string]bool{},
		resumeAt:      map[string]time.Time{},
		retries:       map[string]int{},
		holding:       map[string]bool{},
		calls:         map[string]*convCalls{},
	}
}

func (r *Runner) wrapupSettings() WrapupSettings {
	if r.settings == nil {
		return WrapupDefaults
	}
	return r.settings().WrapupSettings
}

// ToolCall records an ARTEX tool call by one of the runner's conversations,
// for the grace stop at hard. It is the MCP server's tool call hook.
func (r *Runner) ToolCall(identity string) func() {
	id, ok := strings.CutPrefix(identity, "chat/")
	if !ok {
		return func() {}
	}
	return r.busy(id)
}

// busy counts the conversation as active until the returned func is
// called: during an ARTEX tool call, and while a tool call waits for an
// operator's approval, which produces no output.
func (r *Runner) busy(id string) func() {
	w := r.wrapup
	if w == nil {
		return func() {}
	}
	w.callsMu.Lock()
	c := w.activity(id)
	c.inflight++
	c.last = r.now()
	w.callsMu.Unlock()
	return func() {
		w.callsMu.Lock()
		c.inflight--
		c.last = r.now()
		w.callsMu.Unlock()
	}
}

// activity returns id's entry, creating it. w.callsMu must be held.
func (w *runnerWrapup) activity(id string) *convCalls {
	c := w.calls[id]
	if c == nil {
		c = &convCalls{}
		w.calls[id] = c
	}
	return c
}

// touch records output from a conversation's process as activity, so a
// conversation working without ARTEX calls is not taken for quiet.
func (r *Runner) touch(id string) {
	w := r.wrapup
	if w == nil {
		return
	}
	w.callsMu.Lock()
	w.activity(id).last = r.now()
	w.callsMu.Unlock()
}

func (r *Runner) forgetActivity(id string) {
	w := r.wrapup
	if w == nil {
		return
	}
	w.callsMu.Lock()
	if c := w.calls[id]; c != nil && c.inflight == 0 {
		delete(w.calls, id)
	}
	w.callsMu.Unlock()
}

// quietSince is when the conversation last made an ARTEX call or wrote
// output, no earlier than from, and false while it is busy.
func (r *Runner) quietSince(id string, from time.Time) (time.Time, bool) {
	w := r.wrapup
	r.mu.Lock()
	if rc := r.processes[id]; rc != nil && rc.started.After(from) {
		from = rc.started
	}
	r.mu.Unlock()
	w.callsMu.Lock()
	defer w.callsMu.Unlock()
	if c := w.calls[id]; c != nil {
		if c.inflight > 0 {
			return time.Time{}, false
		}
		if c.last.After(from) {
			from = c.last
		}
	}
	return from, true
}

type windowLevel struct {
	window      string
	level       string
	pause       bool
	utilization float64
	resetsAt    *time.Time
}

// rateLimitLevels maps a rate_limit_event to a level for each usage window
// it reports. A rejected window is hard. A window at soft or hard whose
// reset is under wrapupNearReset away is hard with pause set: new claims
// stop until the reset, but conversations are not wound down.
func rateLimitLevels(rl *ChatRateLimit, th tools.WrapupThresholds, now time.Time) []windowLevel {
	var out []windowLevel
	for _, name := range []string{tools.WindowFiveHour, tools.WindowSevenDay} {
		cw, ok := rl.Windows[name]
		if !ok {
			if rl.RateLimitType != name {
				continue
			}
			cw = ChatRateWindow{Status: rl.Status, ResetsAt: rl.ResetsAt}
			switch {
			case rl.Utilization != nil:
				cw.Utilization = *rl.Utilization
			case rl.Status == "rejected":
				cw.Utilization = 1
			default:
				continue
			}
		}
		wl := windowLevel{window: name, utilization: min(max(cw.Utilization, 0), 1)}
		wl.level = th.WrapupLevelForUtilization(name, wl.utilization)
		if cw.Status == "rejected" {
			wl.level = tools.WrapupHard
		}
		if cw.ResetsAt > 0 {
			at := time.Unix(cw.ResetsAt, 0)
			wl.resetsAt = &at
			if wl.level != tools.WrapupNone && at.Sub(now) < wrapupNearReset {
				wl.level, wl.pause = tools.WrapupHard, true
			}
		}
		out = append(out, wl)
	}
	return out
}

func wrapupReason(wl windowLevel) string {
	name := map[string]string{
		tools.WindowFiveHour: "the five-hour usage limit",
		tools.WindowSevenDay: "the weekly usage limit",
		tools.WindowBudget:   "the web runner spend budget",
	}[wl.window]
	switch {
	case wl.pause:
		return name + " resets in under ten minutes; new claims pause until then"
	case wl.level == tools.WrapupHard:
		return name + " is used up or nearly so"
	}
	return name + " is nearly used"
}

// signalWindow sends wl unless it repeats a clear. w.mu must be held.
func (r *Runner) signalWindow(ctx context.Context, wl windowLevel) (*tools.Wrapup, error) {
	w := r.wrapup
	prev, known := w.windows[wl.window]
	if known && prev.level == tools.WrapupNone && wl.level == tools.WrapupNone {
		return nil, nil
	}
	sig := tools.WrapupSignal{Level: wl.level, Window: wl.window, Source: wrapupSource, ResetsAt: wl.resetsAt}
	if wl.level != tools.WrapupNone {
		u := wl.utilization
		sig.Reason, sig.Utilization = wrapupReason(wl), &u
	}
	state, err := tools.SignalWrapup(ctx, w.store, w.explorationID, sig)
	if err != nil {
		return nil, err
	}
	w.windows[wl.window] = windowState{level: wl.level, pause: wl.pause, at: r.now()}
	if (known || wl.level != tools.WrapupNone) && (prev.level != wl.level || prev.pause != wl.pause) && w.changed != nil {
		w.changed(state.Level)
	}
	return state, nil
}

func logWrapupError(err error) {
	if errors.Is(err, tools.ErrWrapupDisabled) {
		slog.Debug("runner wrap-up signal ignored", "err", err)
		return
	}
	slog.Warn("runner wrap-up signal failed", "err", err)
}

// wrapupRateLimit signals each window rl reports and acts on the result.
// holdID is the conversation whose first reading this is, or empty; see
// holdAtStart.
func (r *Runner) wrapupRateLimit(holdID string, rl *ChatRateLimit) {
	w := r.wrapup
	if w == nil || rl == nil {
		return
	}
	s := r.wrapupSettings()
	ctx, cancel := context.WithTimeout(context.Background(), wrapupSignalTO)
	defer cancel()
	levels := rateLimitLevels(rl, s.thresholds(), r.now())
	var state *tools.Wrapup
	w.mu.Lock()
	for _, wl := range levels {
		st, err := r.signalWindow(ctx, wl)
		if err != nil {
			w.mu.Unlock()
			logWrapupError(err)
			return
		}
		if st != nil {
			state = st
		}
	}
	held := false
	if holdID != "" && state != nil {
		held = r.holdAtStart(holdID, state)
	}
	w.mu.Unlock()
	if held {
		go r.hold(holdID, actionLevel(state, r.now()))
	}
	if state != nil {
		r.actOnWrapup(state, s)
	}
}

// holdAtStart reports whether a conversation whose session starts over a
// wrap-up threshold should wait for the operator instead of wrapping up:
// one of the runner's windows is active, the operator has not chosen yet
// this episode, and nobody asked for the wrap-up by hand. It marks the
// conversation messaged and stopping, so actOnWrapup leaves it to hold.
// w.mu must be held.
func (r *Runner) holdAtStart(id string, state *tools.Wrapup) bool {
	w := r.wrapup
	if !r.undecidedWrapup(state) {
		return false
	}
	w.messaged[id] = true
	w.stopping[id] = true
	w.holding[id] = true
	return true
}

// undecidedWrapup reports whether one of the runner's windows has the
// engagement wrapping up, nobody asked for it by hand, and the operator has
// not chosen this episode. w.mu must be held.
func (r *Runner) undecidedWrapup(state *tools.Wrapup) bool {
	if r.wrapup.decided || actionLevel(state, r.now()).Level == tools.WrapupNone {
		return false
	}
	return !slices.ContainsFunc(state.Windows, func(row tools.WrapupRow) bool { return row.Window == tools.WindowManual })
}

// HoldBeforeSend holds a message sent while the stored wrap-up state is
// already one the operator must choose about, before it reaches claude, so
// the session does not start working first. The message is kept and sent if
// the operator proceeds. It reports whether it held the message.
func (r *Runner) HoldBeforeSend(ctx context.Context, id, text string) bool {
	w := r.wrapup
	if w == nil || !tools.WrapupAutomatic {
		return false
	}
	state, err := tools.CurrentWrapup(ctx, w.store, w.explorationID)
	if err != nil {
		slog.Warn("reading wrap-up before a send", "err", err)
		return false
	}
	w.mu.Lock()
	held := r.undecidedWrapup(state)
	w.mu.Unlock()
	if !held {
		return false
	}
	slog.Info("holding a message sent over a wrap-up threshold", "conversation", id)
	r.markHeld(id, actionLevel(state, r.now()), func(c *Conversation) {
		if c.HeldMessage != "" {
			c.HeldMessage += "\n\n"
		}
		c.HeldMessage += text
	})
	return true
}

// hold stops a conversation held by holdAtStart, marks it held, and puts
// the choice in its transcript.
func (r *Runner) hold(id string, row tools.WrapupRow) {
	w := r.wrapup
	defer func() {
		w.mu.Lock()
		delete(w.stopping, id)
		delete(w.holding, id)
		w.mu.Unlock()
	}()
	slog.Info("holding a conversation that started over a wrap-up threshold", "conversation", id, "window", row.Window, "level", row.Level)
	r.stopProcess(id)
	r.markHeld(id, row, nil)
}

// markHeld sets the conversation held, applying also to it, and puts the
// choice in its transcript.
func (r *Runner) markHeld(id string, row tools.WrapupRow, also func(*Conversation)) {
	if _, err := r.store.Update(id, func(c *Conversation) {
		c.Status = ChatStatusHeld
		if also != nil {
			also(c)
		}
	}); err != nil {
		slog.Warn("marking a conversation held", "conversation", id, "err", err)
		return
	}
	r.publishStatus(id, ChatStatusHeld)
	r.emit(id, ChatEvent{
		Kind: ChatKindWrapupHold,
		Text: fmt.Sprintf("Paused: %s, so ARTEX would wrap up this engagement and refuse new work. Choose whether to proceed.", row.Reason),
		Wrapup: &ChatWrapupHold{
			Level: row.Level, Window: row.Window, Reason: row.Reason,
			Utilization: row.Utilization, ResetsAt: row.ResetsAt,
		},
	})
}

// Wrap-up decisions an operator makes about held conversations.
const (
	WrapupDecisionProceed = "proceed"
	WrapupDecisionWrapup  = "wrapup"
)

var errWrapupByHand = errors.New("a wrap-up was requested by hand; clear it on the Tasks page to proceed")

const proceedMessage = "The operator chose to proceed despite the usage limit. Carry on with what you were asked to do."

// WrapupDecided reports whether the operator chose to wrap up this episode.
func (r *Runner) WrapupDecided() bool {
	w := r.wrapup
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.decided
}

// DecideWrapup applies the operator's choice for a session that starts
// over a wrap-up threshold, then resumes every held conversation with it.
// Proceed clears the wrap-up, which also keeps the usage windows from
// setting it again until they reset; it is refused while a wrap-up asked
// for by hand counts. Wrap up keeps it and sends the checklist.
func (r *Runner) DecideWrapup(ctx context.Context, decision string) (*tools.Wrapup, error) {
	w := r.wrapup
	if w == nil {
		return nil, errors.New("wrap-up is not set up for the runner")
	}
	state, err := tools.CurrentWrapup(ctx, w.store, w.explorationID)
	if err != nil {
		return nil, err
	}
	var text string
	switch decision {
	case WrapupDecisionProceed:
		if slices.ContainsFunc(state.Windows, func(row tools.WrapupRow) bool { return row.Window == tools.WindowManual }) {
			return nil, errWrapupByHand
		}
		if state.Active() {
			if state, err = tools.SignalWrapup(ctx, w.store, w.explorationID, tools.WrapupSignal{
				Level: tools.WrapupNone, Window: tools.WindowManual, Source: tools.OriginWebUI,
			}); err != nil {
				return nil, err
			}
			if w.changed != nil {
				w.changed(state.Level)
			}
		}
		text = proceedMessage
	case WrapupDecisionWrapup:
		reason := state.Reason
		if reason == "" {
			reason = "the operator chose to wrap up"
		}
		text = wrapupMessage(reason)
	default:
		return nil, fmt.Errorf("%w: decision must be %s or %s", tools.ErrInvalidWrapup, WrapupDecisionProceed, WrapupDecisionWrapup)
	}
	w.mu.Lock()
	w.decided = decision == WrapupDecisionWrapup && state.Active()
	w.mu.Unlock()

	convs, err := r.store.List()
	if err != nil {
		return nil, err
	}
	for _, c := range convs {
		if c.Status != ChatStatusHeld {
			continue
		}
		w.mu.Lock()
		w.messaged[c.ID] = true
		w.mu.Unlock()
		send, emit := text, true
		if c.HeldMessage != "" && decision == WrapupDecisionProceed {
			send, emit = c.HeldMessage, false
		}
		if _, err := r.store.Update(c.ID, func(c *Conversation) { c.HeldMessage = "" }); err != nil {
			slog.Warn("clearing a held message", "conversation", c.ID, "err", err)
		}
		if err := r.resumeWith(ctx, &c, send, emit); err != nil {
			slog.Warn("resuming a held conversation", "conversation", c.ID, "err", err)
			r.forceIdle(c.ID)
		}
	}
	return state, nil
}

// chatSpend is the runner's spend over every conversation in the store.
func chatSpend(store *ChatStore) (float64, error) {
	convs, err := store.List()
	if err != nil {
		return 0, err
	}
	var total float64
	for _, c := range convs {
		events, err := store.Events(c.ID, 0)
		if err != nil {
			continue
		}
		var last float64
		for _, ev := range events {
			if ev.Kind == ChatKindResult && ev.Usage != nil {
				total += turnCost(last, ev.Usage)
				last = ev.Usage.CostUSD
			}
		}
	}
	return total, nil
}

// signalBudget compares the spend with the budget and signals window budget
// when its level changes or is due a refresh. The spend is read in full at
// first and then every budgetRefresh, so deleted conversations drop out;
// results in between add their turn cost. The first call after a start
// always signals, so a budget turned off clears a row an earlier process
// stored. w.mu must be held.
func (r *Runner) signalBudget(ctx context.Context, s WrapupSettings) (*tools.Wrapup, error) {
	w := r.wrapup
	now := r.now()
	prev, known := w.windows[tools.WindowBudget]
	wl := windowLevel{window: tools.WindowBudget, level: tools.WrapupNone}
	if s.BudgetUSD > 0 {
		if !w.spendRead || now.Sub(w.spendAt) >= budgetRefresh {
			spend, err := chatSpend(r.store)
			if err != nil {
				return nil, err
			}
			w.spend, w.spendRead, w.spendAt = spend, true, now
		}
		share := w.spend / s.BudgetUSD
		wl.utilization = math.Min(share, 1)
		wl.level = s.thresholds().WrapupLevelForUtilization(tools.WindowBudget, share)
	}
	if known && prev.level == wl.level && (wl.level == tools.WrapupNone || now.Sub(prev.at) < budgetRefresh) {
		return nil, nil
	}
	return r.signalWindow(ctx, wl)
}

func (r *Runner) wrapupBudget(s WrapupSettings) {
	w := r.wrapup
	ctx, cancel := context.WithTimeout(context.Background(), wrapupSignalTO)
	defer cancel()
	w.mu.Lock()
	state, err := r.signalBudget(ctx, s)
	w.mu.Unlock()
	if err != nil {
		logWrapupError(err)
		return
	}
	if state != nil {
		r.actOnWrapup(state, s)
	}
}

// wrapupResult adds a turn's cost to the spend and, for a turn that hit the
// usage limit, schedules the conversation's resume at the reset.
func (r *Runner) wrapupResult(id string, res *ChatEvent) {
	w := r.wrapup
	if w == nil {
		return
	}
	if res.APIError == "usage_limit_reached" {
		if c, err := r.store.Get(id); err == nil && c.Health != nil {
			if at := limitResetsAt(c.Health.RateLimit); at > 0 {
				w.mu.Lock()
				w.resumeAt[id] = time.Unix(at, 0)
				w.mu.Unlock()
			}
		}
	}
	if res.Usage != nil && res.Usage.TurnCostUSD != nil {
		w.mu.Lock()
		if w.spendRead {
			w.spend += *res.Usage.TurnCostUSD
		}
		w.mu.Unlock()
	}
	r.wrapupBudget(r.wrapupSettings())
}

// limitResetsAt is when the window that rejected the conversation resets.
func limitResetsAt(rl *ChatRateLimit) int64 {
	if rl == nil {
		return 0
	}
	var at int64
	for _, cw := range rl.Windows {
		if cw.Status == "rejected" && cw.ResetsAt > at {
			at = cw.ResetsAt
		}
	}
	if at == 0 {
		at = rl.ResetsAt
	}
	return at
}

// actionLevel is the highest level among the runner's own windows that
// count. Other windows, such as an operator's request, are left to the
// agents. A window that resets within wrapupNearReset only pauses new
// claims, so it is skipped; reading that from the row keeps the rule across
// restarts and other serve processes, and applies it as a reset nears.
func actionLevel(state *tools.Wrapup, now time.Time) tools.WrapupRow {
	best := tools.WrapupRow{Level: tools.WrapupNone}
	for _, row := range state.Windows {
		if !slices.Contains(runnerWindows, row.Window) || !row.ActiveAt(now) {
			continue
		}
		if row.ResetsAt != nil && row.ResetsAt.Sub(now) < wrapupNearReset {
			continue
		}
		if best.Level == tools.WrapupNone || (row.Level == tools.WrapupHard && best.Level != tools.WrapupHard) {
			best = row
		}
	}
	return best
}

func (r *Runner) runningIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for id, rc := range r.processes {
		if !rc.exited.Load() {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// inTurn reports whether the conversation is running and mid-turn. Only
// those are messaged or stopped: an idle one is doing no work to wrap up.
func (r *Runner) inTurn(id string) bool {
	if !r.Running(id) {
		return false
	}
	c, err := r.store.Get(id)
	return err == nil && c.Status == ChatStatusRunning
}

// actOnWrapup sends each conversation in a turn the wrap-up message once
// per episode and, at hard, stops each one in a turn that has been quiet
// for the grace period.
func (r *Runner) actOnWrapup(state *tools.Wrapup, s WrapupSettings) {
	w := r.wrapup
	now := r.now()
	grace := time.Duration(s.GraceSeconds) * time.Second
	w.mu.Lock()
	row := actionLevel(state, now)
	if row.Level == tools.WrapupNone {
		clear(w.messaged)
		w.decided = false
		w.hardSince = time.Time{}
		w.mu.Unlock()
		return
	}
	if row.Level != tools.WrapupHard {
		w.hardSince = time.Time{}
	} else if w.hardSince.IsZero() {
		w.hardSince = now
	}
	hardSince := w.hardSince
	var message, stop []string
	for _, id := range r.runningIDs() {
		if !r.inTurn(id) {
			continue
		}
		if !w.messaged[id] {
			w.messaged[id] = true
			message = append(message, id)
		}
		if row.Level != tools.WrapupHard || w.stopping[id] {
			continue
		}
		if r.quietFor(id, hardSince, now, grace) {
			w.stopping[id] = true
			stop = append(stop, id)
		}
	}
	w.mu.Unlock()
	for _, id := range message {
		r.sendWrapupMessage(id, row.Reason)
	}
	for _, id := range stop {
		go r.graceStop(id, row, grace, hardSince)
	}
}

func (r *Runner) quietFor(id string, from, now time.Time, grace time.Duration) bool {
	since, quiet := r.quietSince(id, from)
	return quiet && now.Sub(since) >= grace
}

func wrapupMessage(reason string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ARTEX is wrapping up this engagement: %s. Finish the step you are on, then work through this checklist:", reason)
	for i, step := range tools.WrapupChecklist {
		fmt.Fprintf(&b, "\n%d. %s", i+1, step)
	}
	return b.String()
}

func (r *Runner) sendWrapupMessage(id, reason string) {
	text := wrapupMessage(reason)
	r.emit(id, ChatEvent{Kind: ChatKindUser, Text: text})
	if err := r.sendBounded(id, text); err != nil {
		slog.Warn("sending the wrap-up message", "conversation", id, "err", err)
	}
}

const sendTimeout = 2 * time.Second

var errSendTimeout = errors.New("claude did not read its input in time")

// sendBounded is Send with a deadline, since a process that stops reading
// stdin would otherwise block the write once the pipe fills.
func (r *Runner) sendBounded(id, text string) error {
	errc := make(chan error, 1)
	go func() { errc <- r.Send(id, text) }()
	select {
	case err := <-errc:
		return err
	case <-time.After(sendTimeout):
		return errSendTimeout
	}
}

// graceStop stops a conversation that went quiet at hard, after checking
// again that it is still in a turn and quiet. One stopped for a usage
// window is marked limited, to resume at the reset.
func (r *Runner) graceStop(id string, row tools.WrapupRow, grace time.Duration, hardSince time.Time) {
	w := r.wrapup
	defer func() {
		w.mu.Lock()
		delete(w.stopping, id)
		w.mu.Unlock()
	}()
	if !r.inTurn(id) || !r.quietFor(id, hardSince, r.now(), grace) {
		return
	}
	slog.Info("stopping a conversation quiet at hard wrap-up", "conversation", id, "window", row.Window, "grace", grace)
	r.stopProcess(id)
	r.emit(id, ChatEvent{Kind: ChatKindError, Text: fmt.Sprintf("Stopped by wrap-up: no activity for %s while %s.", grace, row.Reason)})
	if row.ResetsAt == nil || row.Window == tools.WindowBudget {
		return
	}
	if _, err := r.store.Update(id, func(c *Conversation) { c.Status = ChatStatusLimited }); err == nil {
		r.publishStatus(id, ChatStatusLimited)
	}
	w.mu.Lock()
	w.resumeAt[id] = *row.ResetsAt
	w.mu.Unlock()
}

// RunWrapup re-checks wrap-up every wrapupTickEvery until ctx ends: it
// refreshes the budget, applies the grace stop, and resumes limited
// conversations when ARTEX_WRAPUP_RESUME is on.
func (r *Runner) RunWrapup(ctx context.Context) {
	if r.wrapup == nil {
		return
	}
	t := time.NewTicker(wrapupTickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.checkWrapup(ctx)
		}
	}
}

func (r *Runner) checkWrapup(ctx context.Context) {
	w := r.wrapup
	s := r.wrapupSettings()
	r.wrapupBudget(s)
	readCtx, cancel := context.WithTimeout(ctx, wrapupSignalTO)
	defer cancel()
	state, err := tools.CurrentWrapup(readCtx, w.store, w.explorationID)
	if err != nil {
		slog.Warn("reading wrap-up state", "err", err)
		return
	}
	r.actOnWrapup(state, s)
	if s.Resume && !r.shuttingDown.Load() {
		r.resumeLimited(ctx, state)
	}
}

const resumeMessage = "The usage limit has reset. Call graph_overview, then pick up the engagement where you left off."

// resumeBackoff is how much later than planned the nth retry of a failed
// resume comes.
func resumeBackoff(n int) time.Duration {
	if n == 0 {
		return 0
	}
	return min(time.Minute<<min(n, 6)-time.Minute, 30*time.Minute)
}

// CancelResume drops a conversation's scheduled resume, for an operator's
// stop, delete or message.
func (r *Runner) CancelResume(id string) {
	w := r.wrapup
	if w == nil {
		return
	}
	w.mu.Lock()
	delete(w.resumeAt, id)
	delete(w.retries, id)
	w.mu.Unlock()
}

// resumeLimited resumes each limited conversation whose reset has passed,
// unless the engagement is at hard. A failed resume is retried with
// backoff.
func (r *Runner) resumeLimited(ctx context.Context, state *tools.Wrapup) {
	w := r.wrapup
	if state.Level == tools.WrapupHard {
		return
	}
	now := r.now()
	var due []string
	w.mu.Lock()
	for id, at := range w.resumeAt {
		if !now.Before(at.Add(wrapupResumeDelay + resumeBackoff(w.retries[id]))) {
			due = append(due, id)
		}
	}
	w.mu.Unlock()
	slices.Sort(due)
	for _, id := range due {
		c, err := r.store.Get(id)
		if err != nil || c.Status != ChatStatusLimited {
			r.CancelResume(id)
			continue
		}
		if err := r.resumeWith(ctx, c, resumeMessage, true); err != nil {
			w.mu.Lock()
			w.retries[id]++
			n := w.retries[id]
			w.mu.Unlock()
			slog.Warn("resuming a limited conversation", "conversation", id, "err", err, "retry_in", resumeBackoff(n))
			continue
		}
		r.CancelResume(id)
		slog.Info("resumed a limited conversation", "conversation", id)
	}
}

// resumeWith starts the conversation if needed and sends text, adding it to
// the transcript unless it is already there.
func (r *Runner) resumeWith(ctx context.Context, c *Conversation, text string, emit bool) error {
	if !r.Running(c.ID) {
		if err := r.Start(ctx, c.ID, c.Model, c.Agent, c.SystemPrompt); err != nil {
			return err
		}
	}
	if emit {
		r.emit(c.ID, ChatEvent{Kind: ChatKindUser, Text: text})
	}
	return r.sendBounded(c.ID, text)
}

const shutdownReason = "the web UI is shutting down"

// shutdownReserve is the part of the shutdown deadline kept back from the
// wrap-up wait: a stop's worst case (the interrupt grace, then the kill's
// wait for output to close) and the HTTP server's own shutdown.
const shutdownReserve = 2*stopGracePeriod + 3*time.Second

// shutdownWrapup gives conversations in a turn a bounded chance to wrap up
// before StopAll interrupts them: it sets hard until ctx's deadline, sends
// the wrap-up message, and waits until each has been quiet for the grace
// period, has ended its turn, or the wait, shared by all of them, runs out.
func (r *Runner) shutdownWrapup(ctx context.Context, ids []string) {
	w := r.wrapup
	if w == nil || !tools.WrapupAutomatic {
		return
	}
	s := r.wrapupSettings()
	now := r.now()
	grace := time.Duration(s.GraceSeconds) * time.Second
	wait := grace
	expires := time.Now().Add(grace + shutdownReserve)
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl)-shutdownReserve)
		expires = dl
	}
	var busy []string
	for _, id := range ids {
		if r.inTurn(id) {
			busy = append(busy, id)
		}
	}
	if len(busy) == 0 || wait <= 0 {
		return
	}
	until := now.Add(wait)
	if cur, err := tools.CurrentWrapup(ctx, w.store, w.explorationID); err == nil && !slices.ContainsFunc(cur.Windows, func(row tools.WrapupRow) bool {
		return row.Window == tools.WindowManual
	}) {
		state, err := tools.SignalWrapup(ctx, w.store, w.explorationID, tools.WrapupSignal{
			Level: tools.WrapupHard, Window: tools.WindowManual, Source: wrapupSource,
			Reason: shutdownReason, ResetsAt: &expires,
		})
		if err != nil {
			slog.Warn("setting wrap-up for shutdown", "err", err)
		} else {
			w.mu.Lock()
			w.shutdownRow = true
			w.mu.Unlock()
			if w.changed != nil {
				w.changed(state.Level)
			}
		}
	}
	w.mu.Lock()
	var message []string
	for _, id := range busy {
		if !w.messaged[id] {
			w.messaged[id] = true
			message = append(message, id)
		}
	}
	w.mu.Unlock()
	for _, id := range message {
		r.sendWrapupMessage(id, shutdownReason)
	}
	slog.Info("waiting for conversations to wrap up before shutdown", "conversations", len(busy), "wait", wait)
	for r.now().Before(until) {
		waiting := false
		for _, id := range busy {
			if r.inTurn(id) && !r.quietFor(id, now, r.now(), grace) {
				waiting = true
			}
		}
		if !waiting {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(shutdownPoll):
		}
	}
}

// endShutdownRow ends the manual hard shutdownWrapup set, if it is still
// the runner's, by moving its expiry to now, which leaves every other window
// as it is. An operator's clear would end them all.
func (r *Runner) endShutdownRow(ctx context.Context) {
	w := r.wrapup
	if w == nil {
		return
	}
	w.mu.Lock()
	set := w.shutdownRow
	w.shutdownRow = false
	w.mu.Unlock()
	if !set {
		return
	}
	cur, err := tools.CurrentWrapup(ctx, w.store, w.explorationID)
	if err != nil {
		slog.Warn("reading wrap-up after shutdown", "err", err)
		return
	}
	i := slices.IndexFunc(cur.Windows, func(row tools.WrapupRow) bool { return row.Window == tools.WindowManual })
	if i < 0 {
		return
	}
	if row := cur.Windows[i]; row.ByAgent || row.Source != wrapupSource || row.Reason != shutdownReason {
		return
	}
	end := time.Now()
	state, err := tools.SignalWrapup(ctx, w.store, w.explorationID, tools.WrapupSignal{
		Level: tools.WrapupHard, Window: tools.WindowManual, Source: wrapupSource,
		Reason: shutdownReason, ResetsAt: &end,
	})
	if err != nil {
		slog.Warn("ending the shutdown wrap-up", "err", err)
		return
	}
	if w.changed != nil {
		w.changed(state.Level)
	}
}
