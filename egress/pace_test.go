package egress

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func tokens(g *Governor, key string) float64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hosts[key].tokens
}

// A wait longer than the deadline takes no token, so a flood of requests that
// time out leaves the bucket where it was and the next request is paced at the
// profile rate, not behind the whole flood.
func TestWaitOverDeadlineTakesNoToken(t *testing.T) {
	t.Parallel()
	g := New(Profile{Name: "test", RPS: 1, Burst: 1})
	if err := g.Wait(context.Background(), "h"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if err := g.Wait(ctx, "h"); !errors.Is(err, ErrPaceBacklog) {
				t.Errorf("err = %v, want ErrPaceBacklog", err)
			}
		})
	}
	wg.Wait()
	if tok := tokens(g, "h"); tok < -0.01 {
		t.Fatalf("bucket at %.2f after timed-out waits, want no debt", tok)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.Wait(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 1100*time.Millisecond {
		t.Errorf("next request waited %v, want at most one token's worth (1s)", took)
	}
	g.mu.Lock()
	sent := g.hosts["h"].sent
	g.mu.Unlock()
	if sent != 202 {
		t.Errorf("sent = %d, want 202: requests sent unpaced still count", sent)
	}
}

// A client that goes away mid-wait gives its token back and is not counted,
// since nothing is sent. One that is gone before the wait takes nothing.
func TestWaitCancelRefundsToken(t *testing.T) {
	t.Parallel()
	g := New(Profile{Name: "test", RPS: 1, Burst: 1})
	if err := g.Wait(context.Background(), "h"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	if err := g.Wait(ctx, "h"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if err := g.Wait(ctx, "h"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if tok := tokens(g, "h"); tok < -0.01 {
		t.Errorf("bucket at %.2f after cancelled waits, want no debt", tok)
	}
	g.mu.Lock()
	sent := g.hosts["h"].sent
	g.mu.Unlock()
	if sent != 1 {
		t.Errorf("sent = %d, want 1", sent)
	}
}

// An enrich/governed request cancelled mid-sleep gives its reserved token back
// and frees its host slot, so later requests to the same host see no debt.
func TestAcquireCancelRefundsToken(t *testing.T) {
	t.Parallel()
	g := New(Profile{Name: "test", RPS: 1, Burst: 1, MaxPerHost: 1, MaxGlobal: 1})
	release, err := g.acquire(context.Background(), "h")
	if err != nil {
		t.Fatal(err)
	}
	release()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := g.acquire(ctx, "h"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if tok := tokens(g, "h"); tok < -0.01 {
		t.Errorf("bucket at %.2f after cancelled acquire sleep, want no debt", tok)
	}
	g.mu.Lock()
	sent := g.hosts["h"].sent
	slotsUsed := len(g.hosts["h"].slots)
	g.mu.Unlock()
	if sent != 1 {
		t.Errorf("sent = %d, want 1", sent)
	}
	if slotsUsed != 0 {
		t.Errorf("host slots in use = %d, want 0", slotsUsed)
	}
}
