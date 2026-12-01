package agent

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type modelProgressKey struct{}

// ReportModelProgress records provider response progress without emitting a
// text or reasoning delta. It is a no-op unless response tracking is enabled.
func ReportModelProgress(ctx context.Context) {
	if noteProgress, ok := ctx.Value(modelProgressKey{}).(func()); ok {
		noteProgress()
	}
}

func withModelIdleTimeout(
	parent context.Context,
	modelRef string,
	timeout time.Duration,
	trackModelResponses bool,
) (ctx context.Context, noteProgress func(), finish func() error) {
	ctx, cancel := context.WithCancelCause(parent)
	progress := "text or reasoning"
	if trackModelResponses {
		progress = "response progress"
	}
	idleErr := fmt.Errorf(
		"model %q idle timeout after %s without %s: %w",
		modelRef, timeout, progress, context.DeadlineExceeded,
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
	if trackModelResponses {
		ctx = context.WithValue(ctx, modelProgressKey{}, noteProgress)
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
