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
