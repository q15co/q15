package agent

import (
	"context"
	"fmt"
	"sync"
	"time"
)

func withModelIdleTimeout(
	parent context.Context,
	modelRef string,
	timeout time.Duration,
) (ctx context.Context, noteProgress func(), finish func() error) {
	ctx, cancel := context.WithCancelCause(parent)
	idleErr := fmt.Errorf(
		"model %q idle timeout after %s without text or reasoning: %w",
		modelRef, timeout, context.DeadlineExceeded,
	)
	var mu sync.Mutex
	deadline := time.Now().Add(timeout)
	timer := time.AfterFunc(timeout, func() {
		mu.Lock()
		defer mu.Unlock()
		// Reset can leave a callback from the previous deadline queued.
		if !time.Now().Before(deadline) {
			cancel(idleErr)
		}
	})
	noteProgress = func() {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		if !now.Before(deadline) {
			cancel(idleErr)
			return
		}
		deadline = now.Add(timeout)
		timer.Reset(timeout)
	}
	finish = func() error {
		mu.Lock()
		defer mu.Unlock()
		timer.Stop()
		if !time.Now().Before(deadline) {
			cancel(idleErr)
		}
		cancel(nil)
		if context.Cause(ctx) == idleErr {
			return idleErr
		}
		return nil
	}
	return ctx, noteProgress, finish
}
