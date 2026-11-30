package subagent

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/q15co/q15/systems/agent/internal/agent"
	"github.com/q15co/q15/systems/agent/internal/conversation"
)

func TestSessionFailsWhenModelNeverStreams(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		model := &recordingModel{complete: func(
			ctx context.Context,
			_ string,
			_ []conversation.Message,
			_ []agent.ToolDefinition,
			_ int,
		) (agent.ModelClientResult, error) {
			select {
			case <-ctx.Done():
				return agent.ModelClientResult{}, ctx.Err()
			case <-release:
				return assistantResult("unexpected"), nil
			}
		}}
		manager := newTestManager(t, model)

		start := time.Now()
		session, err := manager.Start(StartRequest{
			ModelRef: "child",
			Task:     "answer after the provider starts streaming",
		})
		if err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		const wantIdleTimeout = 5 * time.Minute
		select {
		case <-session.done:
		case <-time.After(wantIdleTimeout + time.Minute):
			t.Fatalf("session %s did not fail within %s", session.ID, wantIdleTimeout+time.Minute)
		}
		if got := time.Since(start); got != wantIdleTimeout {
			t.Fatalf("session failed after %s, want %s", got, wantIdleTimeout)
		}

		read := session.Read(0, defaultMaxOutput)
		for _, want := range []string{
			"Status: failed\n",
			"Error: model complete:",
			"model \"child\" idle timeout after 5m0s",
			"\n[1] failed: model complete:",
		} {
			if !strings.Contains(read, want) {
				t.Errorf("session read = %q, want it to contain %q", read, want)
			}
		}
	})
}

// streamingProgressModel streams content deltas between two sleeps, so a
// test can place progress inside the idle window and still return after the
// original deadline would have expired.
type streamingProgressModel struct {
	stream func(ctx context.Context, onDelta func(string)) (agent.ModelClientResult, error)
}

func (m *streamingProgressModel) Complete(
	ctx context.Context,
	_ string,
	_ []conversation.Message,
	_ []agent.ToolDefinition,
) (agent.ModelClientResult, error) {
	return m.CompleteStream(ctx, "", nil, nil, nil)
}

func (m *streamingProgressModel) CompleteStream(
	ctx context.Context,
	_ string,
	_ []conversation.Message,
	_ []agent.ToolDefinition,
	onDelta func(string),
) (agent.ModelClientResult, error) {
	return m.stream(ctx, onDelta)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// TestSessionSurvivesProgressInsideIdleWindow covers the subagent wrapper: a
// provider that streams through CompleteStream must reach the engine's
// progress callback, or a long generation fails at the idle deadline while
// chunks are still arriving. The manager binds its own client wrapper, so this
// exercises the same path production sessions take.
func TestSessionSurvivesProgressInsideIdleWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := &streamingProgressModel{stream: func(
			ctx context.Context,
			onDelta func(string),
		) (agent.ModelClientResult, error) {
			// The first chunk lands inside the five-minute window; the call
			// only returns after that original deadline would have expired.
			if err := sleepContext(ctx, 4*time.Minute); err != nil {
				return agent.ModelClientResult{}, err
			}
			if onDelta != nil {
				// Per-chunk entries would fill the default session read budget.
				for range 1000 {
					onDelta("still working")
				}
			}
			if err := sleepContext(ctx, 2*time.Minute); err != nil {
				return agent.ModelClientResult{}, err
			}
			return assistantResult("done"), nil
		}}
		manager := newTestManager(t, model)

		start := time.Now()
		session, err := manager.Start(StartRequest{
			ModelRef: "child",
			Task:     "stream past the idle window",
		})
		if err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		select {
		case <-session.done:
		case <-time.After(10 * time.Minute):
			t.Fatalf("session %s did not finish", session.ID)
		}
		if got := time.Since(start); got != 6*time.Minute {
			t.Fatalf(
				"session finished after %s, want 6m0s: streamed progress must reset the idle timer",
				got,
			)
		}

		read := session.Read(0, defaultMaxOutput)
		if strings.Contains(read, "idle timeout") {
			t.Fatalf("session read = %q, want no idle timeout", read)
		}
		if !strings.Contains(read, "Status: completed\n") {
			t.Fatalf("session read = %q, want a completed session", read)
		}
		if !strings.Contains(read, "completed: done\n") {
			t.Fatal("default session read omitted the completion event and answer")
		}
	})
}
