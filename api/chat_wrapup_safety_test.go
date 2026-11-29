package api

import (
	"context"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func (h *wrapupHarness) resumeScheduled(id string) bool {
	h.r.wrapup.mu.Lock()
	defer h.r.wrapup.mu.Unlock()
	_, ok := h.r.wrapup.resumeAt[id]
	return ok
}

// settle gives a grace stop started in the background time to act.
func settle() { time.Sleep(150 * time.Millisecond) }

func TestRunnerLeavesIdleConversationsAloneAtHard(t *testing.T) {
	h := newWrapupHarness(t)
	h.set(func(s *WrapupSettings) { s.Resume = true })
	idle, _ := h.chat.Create(CreateConversationRequest{})
	if err := h.r.Start(context.Background(), idle.ID, "", "", ""); err != nil {
		t.Fatal(err)
	}
	h.r.wrapupRateLimit("", fiveHour(0.96, h.clock.Now().Add(2*time.Hour)))
	h.clock.Advance(10 * time.Minute)
	h.r.checkWrapup(context.Background())
	settle()
	c, _ := h.chat.Get(idle.ID)
	if !h.r.Running(idle.ID) || c.Status != ChatStatusIdle || h.resumeScheduled(idle.ID) || h.linesContaining("wrapping up") != 0 {
		t.Fatalf("idle conversation touched at hard: running=%v status=%s resume=%v", h.r.Running(idle.ID), c.Status, h.resumeScheduled(idle.ID))
	}
}

func TestRunnerOperatorStopCancelsResume(t *testing.T) {
	h := newWrapupHarness(t)
	h.set(func(s *WrapupSettings) { s.Resume = true })
	id := h.startBusy(t)
	reset := h.clock.Now().Add(time.Hour)
	h.chat.Update(id, func(c *Conversation) {
		c.Status = ChatStatusLimited
		c.Health = &ChatHealth{RateLimit: &ChatRateLimit{Status: "rejected", Windows: map[string]ChatRateWindow{"five_hour": {Utilization: 1, ResetsAt: reset.Unix(), Status: "rejected"}}}}
	})
	h.r.wrapupResult(id, &ChatEvent{Kind: ChatKindResult, APIError: "usage_limit_reached"})
	if !h.resumeScheduled(id) {
		t.Fatal("no resume scheduled for a usage-limit stop")
	}
	if err := h.r.Stop(id); err != nil {
		t.Fatal(err)
	}
	if c, _ := h.chat.Get(id); c.Status != ChatStatusIdle || h.resumeScheduled(id) {
		t.Fatalf("after an operator stop: status %s, resume scheduled %v", c.Status, h.resumeScheduled(id))
	}
	h.clock.Advance(2 * time.Hour)
	h.r.checkWrapup(context.Background())
	settle()
	if h.r.Running(id) {
		t.Fatal("an operator-stopped conversation was resumed")
	}
}

func TestRunnerPauseReadFromTheStoredRow(t *testing.T) {
	h := newWrapupHarness(t)
	soon := h.clock.Now().Add(8 * time.Minute)
	h.store.wrapupMu.Lock()
	h.store.wrapup = []tools.WrapupRow{{Window: tools.WindowFiveHour, Level: tools.WrapupHard, Reason: "paused", Source: wrapupSource, ResetsAt: &soon, ExpiresAt: &soon}}
	h.store.wrapupMu.Unlock()
	id := h.startBusy(t)
	h.r.checkWrapup(context.Background())
	h.clock.Advance(4 * time.Minute)
	h.r.checkWrapup(context.Background())
	settle()
	if !h.r.Running(id) || h.linesContaining("wrapping up") != 0 {
		t.Fatal("a pause row from another process wound a conversation down")
	}
}

func TestRunnerPausesAsTheResetNears(t *testing.T) {
	h := newWrapupHarness(t)
	id := h.startBusy(t)
	h.r.wrapupRateLimit("", fiveHour(0.96, h.clock.Now().Add(12*time.Minute)))
	h.clock.Advance(4 * time.Minute)
	h.r.checkWrapup(context.Background())
	settle()
	if !h.r.Running(id) {
		t.Fatal("stopped with the reset 8 minutes away")
	}
}

func TestRunnerGraceCountsOutputAndCallEnds(t *testing.T) {
	h := newWrapupHarness(t)
	id := h.startBusy(t)
	h.r.wrapupRateLimit("", fiveHour(0.96, h.clock.Now().Add(2*time.Hour)))

	h.clock.Advance(2 * time.Minute)
	h.r.touch(id)
	h.clock.Advance(2 * time.Minute)
	h.r.checkWrapup(context.Background())
	settle()
	if !h.r.Running(id) {
		t.Fatal("stopped two minutes after its last output")
	}

	done := h.r.ToolCall("chat/" + id)
	h.clock.Advance(5 * time.Minute)
	done()
	h.clock.Advance(2 * time.Minute)
	h.r.checkWrapup(context.Background())
	settle()
	if !h.r.Running(id) {
		t.Fatal("stopped two minutes after an ARTEX call ended")
	}
	h.clock.Advance(time.Minute + time.Second)
	h.r.checkWrapup(context.Background())
	waitFor(t, func() bool { return !h.r.Running(id) })
}

func TestRunnerGraceStopRechecksBeforeStopping(t *testing.T) {
	h := newWrapupHarness(t)
	id := h.startBusy(t)
	resets := h.clock.Now().Add(2 * time.Hour)
	hardSince := h.clock.Now()
	h.clock.Advance(4 * time.Minute)
	h.r.touch(id)
	row := tools.WrapupRow{Window: tools.WindowFiveHour, Level: tools.WrapupHard, Reason: "near", ResetsAt: &resets}
	h.r.graceStop(id, row, 3*time.Minute, hardSince)
	if !h.r.Running(id) || h.resumeScheduled(id) {
		t.Fatal("graceStop stopped a conversation that became active after it was picked")
	}
}

func TestRunnerGraceCountsFromProcessStart(t *testing.T) {
	h := newWrapupHarness(t)
	h.r.wrapupRateLimit("", fiveHour(0.96, h.clock.Now().Add(2*time.Hour)))
	h.r.checkWrapup(context.Background())
	h.clock.Advance(10 * time.Minute)
	id := h.startBusy(t)
	h.r.checkWrapup(context.Background())
	settle()
	if !h.r.Running(id) {
		t.Fatal("a conversation started after hard began was stopped at once")
	}
	h.clock.Advance(3*time.Minute + time.Second)
	h.r.checkWrapup(context.Background())
	waitFor(t, func() bool { return !h.r.Running(id) })
}

func TestRunnerBudgetStopIsNotLimited(t *testing.T) {
	h := newWrapupHarness(t)
	h.set(func(s *WrapupSettings) { s.BudgetUSD = 1; s.Resume = true })
	seedSpend(t, h.chat, 2)
	id := h.startBusy(t)
	h.r.checkWrapup(context.Background())
	h.clock.Advance(3*time.Minute + time.Second)
	h.r.checkWrapup(context.Background())
	waitFor(t, func() bool { return !h.r.Running(id) })
	settle()
	if c, _ := h.chat.Get(id); c.Status == ChatStatusLimited || h.resumeScheduled(id) {
		t.Fatalf("a budget stop marked the conversation %s, resume scheduled %v", c.Status, h.resumeScheduled(id))
	}
}
