package egress

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// ErrPaceBacklog is returned by Wait when the host's queue is longer than ctx
// allows. No token was taken. It matches context.DeadlineExceeded too.
var ErrPaceBacklog = fmt.Errorf("pacing backlog longer than the wait limit: %w", context.DeadlineExceeded)

// Wait paces one request to hostKey under the current profile. See
// Governor.Wait.
func Wait(ctx context.Context, hostKey string) error { return Current().Wait(ctx, hostKey) }

// Wait takes a token of the host's bucket plus the jitter, as a governed request
// does, and counts the request in the host's noise counter. It takes no
// in-flight slot, and nothing is cached, coalesced or retried. Off, it returns
// at once and counts nothing.
//
// When the wait would outlast ctx's deadline, no token is taken: Wait holds the
// request until the deadline and returns ErrPaceBacklog, so the caller can send
// it unpaced without pushing every later request back. A wait cut short by ctx
// gives its token back. The request is counted unless ctx was cancelled, which
// means the client is gone and nothing is sent.
func (g *Governor) Wait(ctx context.Context, hostKey string) error {
	if g.off() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h := g.host(hostKey)
	limit := time.Duration(math.MaxInt64)
	if dl, ok := ctx.Deadline(); ok {
		limit = time.Until(dl)
	}
	jitter := g.jitter()
	wait, ok := g.reserveWithin(h, limit-jitter)
	var err error
	if !ok {
		<-ctx.Done()
		err = ctx.Err()
		if errors.Is(err, context.DeadlineExceeded) {
			err = ErrPaceBacklog
		}
	} else if err = sleep(ctx, wait+jitter); err != nil {
		g.refund(h)
	}
	if !errors.Is(err, context.Canceled) {
		g.mu.Lock()
		h.sent++
		g.mu.Unlock()
	}
	return err
}
