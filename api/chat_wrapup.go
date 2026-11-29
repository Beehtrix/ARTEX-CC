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
	messaged  map[string]bool
	hardSince time.Time
	stopping  map[string]bool
	resumeAt  map[string]time.Time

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
	w := r.wrapup
	if !ok || w == nil {
		return func() {}
	}
	w.callsMu.Lock()
	c := w.calls[id]
	if c == nil {
		c = &convCalls{}
		w.calls[id] = c
	}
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

// quietSince is when the conversation last had an ARTEX call open or end,
// no earlier than from, and false while a call is in flight.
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

func (r *Runner) wrapupRateLimit(rl *ChatRateLimit) {
	w := r.wrapup
	if w == nil || rl == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), wrapupSignalTO)
	defer cancel()
	levels := rateLimitLevels(rl, r.wrapupSettings().thresholds(), r.now())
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
	w.mu.Unlock()
	if state != nil {
		r.actOnWrapup(state)
	}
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
				total += costDelta(last, ev.Usage.CostUSD)
				last = ev.Usage.CostUSD
			}
		}
	}
	return total, nil
}

// signalBudget compares the spend with the budget, rereading it when rescan
// is set, and signals window budget when its level changes or is due a
// refresh. w.mu must be held.
func (r *Runner) signalBudget(ctx context.Context, rescan bool) (*tools.Wrapup, error) {
	w := r.wrapup
	budget := r.wrapupSettings().BudgetUSD
	prev, known := w.windows[tools.WindowBudget]
	wl := windowLevel{window: tools.WindowBudget, level: tools.WrapupNone}
	if budget > 0 {
		if rescan || !w.spendRead {
			spend, err := chatSpend(r.store)
			if err != nil {
				return nil, err
			}
			w.spend, w.spendRead = spend, true
		}
		share := w.spend / budget
		wl.utilization = math.Min(share, 1)
		wl.level = r.wrapupSettings().thresholds().WrapupLevelForUtilization(tools.WindowBudget, share)
	}
	if known && prev.level == wl.level && (wl.level == tools.WrapupNone || r.now().Sub(prev.at) < budgetRefresh) {
		return nil, nil
	}
	if !known && wl.level == tools.WrapupNone && budget <= 0 {
		return nil, nil
	}
	return r.signalWindow(ctx, wl)
}

func (r *Runner) wrapupBudget(rescan bool) {
	w := r.wrapup
	ctx, cancel := context.WithTimeout(context.Background(), wrapupSignalTO)
	defer cancel()
	w.mu.Lock()
	state, err := r.signalBudget(ctx, rescan)
	w.mu.Unlock()
	if err != nil {
		logWrapupError(err)
		return
	}
	if state != nil {
		r.actOnWrapup(state)
	}
}

// wrapupResult updates the spend after a turn and, for a turn that hit the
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
	r.wrapupBudget(true)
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
// count and are not paused. Other windows, such as an operator's request,
// are left to the agents.
func (w *runnerWrapup) actionLevel(state *tools.Wrapup, now time.Time) tools.WrapupRow {
	best := tools.WrapupRow{Level: tools.WrapupNone}
	for _, row := range state.Windows {
		if !slices.Contains(runnerWindows, row.Window) || w.windows[row.Window].pause || !row.ActiveAt(now) {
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

// actOnWrapup sends each conversation in a turn the wrap-up message once
// per episode and, at hard, stops each one that made no ARTEX call for the
// grace period.
func (r *Runner) actOnWrapup(state *tools.Wrapup) {
	w := r.wrapup
	now := r.now()
	grace := time.Duration(r.wrapupSettings().GraceSeconds) * time.Second
	w.mu.Lock()
	row := w.actionLevel(state, now)
	if row.Level == tools.WrapupNone {
		clear(w.messaged)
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
		if !w.messaged[id] {
			if c, err := r.store.Get(id); err == nil && c.Status == ChatStatusRunning {
				w.messaged[id] = true
				message = append(message, id)
			}
		}
		if row.Level != tools.WrapupHard || w.stopping[id] {
			continue
		}
		if since, quiet := r.quietSince(id, hardSince); quiet && now.Sub(since) >= grace {
			w.stopping[id] = true
			stop = append(stop, id)
		}
	}
	w.mu.Unlock()
	for _, id := range message {
		r.sendWrapupMessage(id, row.Reason)
	}
	for _, id := range stop {
		go r.graceStop(id, row, grace)
	}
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
	if err := r.Send(id, text); err != nil {
		slog.Warn("sending the wrap-up message", "conversation", id, "err", err)
	}
}

// graceStop stops a conversation that went quiet at hard. One stopped for a
// usage window is marked limited, to resume at the reset.
func (r *Runner) graceStop(id string, row tools.WrapupRow, grace time.Duration) {
	w := r.wrapup
	slog.Info("stopping a conversation quiet at hard wrap-up", "conversation", id, "window", row.Window, "grace", grace)
	_ = r.Stop(id)
	r.emit(id, ChatEvent{Kind: ChatKindError, Text: fmt.Sprintf("Stopped by wrap-up: no ARTEX calls for %s while %s.", grace, row.Reason)})
	limited := row.ResetsAt != nil && row.Window != tools.WindowBudget
	if limited {
		if _, err := r.store.Update(id, func(c *Conversation) { c.Status = ChatStatusLimited }); err == nil {
			r.publishStatus(id, ChatStatusLimited)
		}
	}
	w.mu.Lock()
	if limited {
		w.resumeAt[id] = *row.ResetsAt
	}
	delete(w.stopping, id)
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
	r.wrapupBudget(false)
	readCtx, cancel := context.WithTimeout(ctx, wrapupSignalTO)
	defer cancel()
	state, err := tools.CurrentWrapup(readCtx, w.store, w.explorationID)
	if err != nil {
		slog.Warn("reading wrap-up state", "err", err)
		return
	}
	r.actOnWrapup(state)
	if r.wrapupSettings().Resume {
		r.resumeLimited(ctx, state)
	}
}

const resumeMessage = "The usage limit has reset. Call graph_overview, then pick up the engagement where you left off."

// resumeLimited resumes each limited conversation whose reset has passed,
// unless the engagement is at hard.
func (r *Runner) resumeLimited(ctx context.Context, state *tools.Wrapup) {
	w := r.wrapup
	if state.Level == tools.WrapupHard {
		return
	}
	now := r.now()
	var due []string
	w.mu.Lock()
	for id, at := range w.resumeAt {
		if !now.Before(at.Add(wrapupResumeDelay)) {
			due = append(due, id)
		}
	}
	w.mu.Unlock()
	slices.Sort(due)
	for _, id := range due {
		c, err := r.store.Get(id)
		if err != nil || c.Status != ChatStatusLimited {
			w.mu.Lock()
			delete(w.resumeAt, id)
			w.mu.Unlock()
			continue
		}
		if !r.Running(id) {
			if err := r.Start(ctx, id, c.Model, c.Agent, c.SystemPrompt); err != nil {
				slog.Warn("resuming a limited conversation", "conversation", id, "err", err)
				continue
			}
		}
		r.emit(id, ChatEvent{Kind: ChatKindUser, Text: resumeMessage})
		if err := r.Send(id, resumeMessage); err != nil {
			slog.Warn("resuming a limited conversation", "conversation", id, "err", err)
			continue
		}
		w.mu.Lock()
		delete(w.resumeAt, id)
		w.mu.Unlock()
		slog.Info("resumed a limited conversation", "conversation", id)
	}
}

// shutdownWrapup gives conversations in a turn a bounded chance to wrap up
// before StopAll interrupts them: it sets hard until ctx's deadline, sends
// the wrap-up message, and waits until each has made no ARTEX call for the
// grace period, has ended its turn, or the deadline nears.
func (r *Runner) shutdownWrapup(ctx context.Context, ids []string) {
	w := r.wrapup
	if w == nil || !tools.WrapupAutomatic {
		return
	}
	now := r.now()
	grace := time.Duration(r.wrapupSettings().GraceSeconds) * time.Second
	wait := grace
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl)-stopGracePeriod-time.Second)
	}
	until := now.Add(wait)
	var busy []string
	for _, id := range ids {
		if c, err := r.store.Get(id); err == nil && c.Status == ChatStatusRunning {
			busy = append(busy, id)
		}
	}
	if len(busy) == 0 || !until.After(now) {
		return
	}
	expires := until.Add(stopGracePeriod)
	if cur, err := tools.CurrentWrapup(ctx, w.store, w.explorationID); err == nil && !slices.ContainsFunc(cur.Windows, func(row tools.WrapupRow) bool {
		return row.Window == tools.WindowManual
	}) {
		state, err := tools.SignalWrapup(ctx, w.store, w.explorationID, tools.WrapupSignal{
			Level: tools.WrapupHard, Window: tools.WindowManual, Source: wrapupSource,
			Reason: "the web UI is shutting down", ResetsAt: &expires,
		})
		if err != nil {
			slog.Warn("setting wrap-up for shutdown", "err", err)
		} else if w.changed != nil {
			w.changed(state.Level)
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
		r.sendWrapupMessage(id, "the web UI is shutting down")
	}
	slog.Info("waiting for conversations to wrap up before shutdown", "conversations", len(busy), "until", until)
	for r.now().Before(until) {
		waiting := false
		for _, id := range busy {
			c, err := r.store.Get(id)
			if err != nil || !r.Running(id) || c.Status != ChatStatusRunning {
				continue
			}
			if since, quiet := r.quietSince(id, now); !quiet || r.now().Sub(since) < grace {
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
