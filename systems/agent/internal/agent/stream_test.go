package agent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/q15co/q15/systems/agent/internal/conversation"
)

type streamingTestClient struct {
	fakeModelClient
	stream func(context.Context, string, []conversation.Message, []ToolDefinition, func(string)) (ModelClientResult, error)
}

func (c *streamingTestClient) CompleteStream(
	ctx context.Context,
	model string,
	messages []conversation.Message,
	tools []ToolDefinition,
	onDelta func(string),
) (ModelClientResult, error) {
	return c.stream(ctx, model, messages, tools, onDelta)
}

type reasoningStreamingTestClient struct {
	streamingTestClient
	streamReasoning func(context.Context, string, []conversation.Message, []ToolDefinition, func(string), func(string)) (ModelClientResult, error)
}

func (c *reasoningStreamingTestClient) CompleteStreamWithReasoning(
	ctx context.Context,
	model string,
	messages []conversation.Message,
	tools []ToolDefinition,
	onDelta func(string),
	onReasoning func(string),
) (ModelClientResult, error) {
	return c.streamReasoning(ctx, model, messages, tools, onDelta, onReasoning)
}

func TestEngineModelIdleTimeout(t *testing.T) {
	const idleTimeout = time.Minute
	const delay = 50 * time.Second
	type fragment struct {
		text, reasoning  string
		providerProgress bool
	}
	tests := []struct {
		name                  string
		fragments             []fragment
		trackProviderProgress bool
		cancel                bool
		want                  time.Duration
		wantErr               error
	}{
		{name: "no first output", want: idleTimeout, wantErr: context.DeadlineExceeded},
		{
			name: "empty fragments are idle", fragments: []fragment{{}},
			want: idleTimeout, wantErr: context.DeadlineExceeded,
		},
		{
			name: "stall after text", fragments: []fragment{{text: "working"}},
			want: delay + idleTimeout, wantErr: context.DeadlineExceeded,
		},
		{
			name:      "reasoning and text both rearm the timer",
			fragments: []fragment{{reasoning: "thinking"}, {text: "done"}, {}},
			want:      3 * delay,
		},
		{
			name:                  "stall after provider progress",
			fragments:             []fragment{{providerProgress: true}},
			trackProviderProgress: true,
			want:                  delay + idleTimeout,
			wantErr:               context.DeadlineExceeded,
		},
		{
			name:      "text timeout ignores other provider progress",
			fragments: []fragment{{providerProgress: true}},
			want:      idleTimeout,
			wantErr:   context.DeadlineExceeded,
		},
		{name: "parent cancellation", cancel: true, want: delay, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*idleTimeout)
				defer cancel()
				if tt.cancel {
					time.AfterFunc(delay, cancel)
				}
				client := &reasoningStreamingTestClient{streamReasoning: func(
					ctx context.Context, _ string, _ []conversation.Message, _ []ToolDefinition,
					onDelta, onReasoning func(string),
				) (ModelClientResult, error) {
					for _, chunk := range tt.fragments {
						time.Sleep(delay)
						if chunk.providerProgress {
							ReportModelProgress(ctx)
						}
						onDelta(chunk.text)
						onReasoning(chunk.reasoning)
					}
					if tt.wantErr != nil {
						<-ctx.Done()
					}
					return assistantResult("done"), ctx.Err()
				}}
				engine := NewEngine(client, nil, []string{"pinned"})
				if tt.trackProviderProgress {
					engine.SetModelResponseIdleTimeout(idleTimeout)
				} else {
					engine.SetModelIdleTimeout(idleTimeout)
				}
				start := time.Now()
				result, err := engine.Run(ctx, EngineRequest{})
				if got := time.Since(start); got != tt.want {
					t.Fatalf("elapsed = %s, want %s", got, tt.want)
				}
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Run() error = %v, want %v", err, tt.wantErr)
				}
				if tt.wantErr == context.DeadlineExceeded &&
					!strings.Contains(err.Error(), `model "pinned" idle timeout after 1m0s`) {
					t.Fatalf("Run() did not identify the idle model and duration: %v", err)
				}
				if tt.wantErr == nil && result.FinalText != "done" {
					t.Fatalf("final text = %q, want done", result.FinalText)
				}
			})
		})
	}
}

func TestEngineModelIdleTimeoutStartsFreshOnFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const idleTimeout = time.Minute
		ctx, cancel := context.WithTimeout(t.Context(), 3*idleTimeout)
		defer cancel()
		client := &streamingTestClient{stream: func(
			ctx context.Context, model string, _ []conversation.Message, _ []ToolDefinition,
			onDelta func(string),
		) (ModelClientResult, error) {
			if model == "idle" {
				<-ctx.Done()
				return ModelClientResult{}, ctx.Err()
			}
			time.Sleep(idleTimeout - time.Second)
			onDelta("done")
			return assistantResult("done"), ctx.Err()
		}}
		engine := NewEngine(client, nil, []string{"idle", "fallback"})
		engine.SetModelIdleTimeout(idleTimeout)
		start := time.Now()
		result, err := engine.Run(ctx, EngineRequest{})
		if err != nil || result.ModelRef != "fallback" || result.FinalText != "done" {
			t.Fatalf("Run() = %#v, %v, want fallback success", result, err)
		}
		if got, want := time.Since(start), 2*idleTimeout-time.Second; got != want {
			t.Fatalf("elapsed = %s, want %s", got, want)
		}
	})
}

func TestLoopReasoningStreamingPreservesTranscriptAndEventOrder(t *testing.T) {
	result := ModelClientResult{Messages: []conversation.Message{conversation.AssistantMessage(
		conversation.Reasoning("consider carefully", nil), conversation.Text("All done", ""),
	)}}
	input := userTextMessage("hello")
	input.UserTemporal = &conversation.UserTemporalMetadata{
		TimeLocal: time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC),
	}
	batchStore := &fakeConversationStore{}
	batch := NewLoop(&fakeModelClient{results: []ModelClientResult{result}}, nil,
		[]string{"model"}, DefaultSystemPrompt, batchStore, 3)
	want, err := batch.Reply(context.Background(), input, nil)
	if err != nil {
		t.Fatal(err)
	}
	var events []RunEvent
	client := &reasoningStreamingTestClient{streamReasoning: func(
		ctx context.Context, model string, _ []conversation.Message, _ []ToolDefinition,
		onDelta func(string), onReasoning func(string),
	) (ModelClientResult, error) {
		before := len(events)
		onReasoning("")
		onDelta("")
		if len(events) != before {
			t.Fatal("empty delta was emitted")
		}
		for _, fragment := range []struct {
			emit func(string)
			kind RunEventType
			text string
		}{
			{onReasoning, RunEventModelReasoningDelta, "consider "},
			{onReasoning, RunEventModelReasoningDelta, "carefully"},
			{onDelta, RunEventModelTurnDelta, "All "},
			{onDelta, RunEventModelTurnDelta, "done"},
		} {
			fragment.emit(fragment.text)
			last := events[len(events)-1]
			if last.Type != fragment.kind || last.Delta != fragment.text ||
				last.ModelRef != model || last.Turn != 0 || last.At.IsZero() {
				t.Fatalf("delta was not observed synchronously: %#v", last)
			}
		}
		return result, ctx.Err()
	}}
	streamStore := &fakeConversationStore{}
	loop := NewLoop(client, nil, []string{"model"}, DefaultSystemPrompt, streamStore, 3)
	got, err := loop.Reply(context.Background(), input, RunObserverFunc(
		func(_ context.Context, event RunEvent) { events = append(events, event) },
	))
	if err != nil || !reflect.DeepEqual(got, want) ||
		!reflect.DeepEqual(streamStore.lastAppend, batchStore.lastAppend) {
		t.Fatalf(
			"reasoning stream changed reply or transcript: got %#v, want %#v, err=%v",
			got,
			want,
			err,
		)
	}
	var types []RunEventType
	for _, event := range events {
		types = append(types, event.Type)
	}
	wantTypes := []RunEventType{RunEventRunStarted, RunEventModelTurnStarted,
		RunEventModelReasoningDelta, RunEventModelReasoningDelta,
		RunEventModelTurnDelta, RunEventModelTurnDelta, RunEventRunFinished}
	if !reflect.DeepEqual(types, wantTypes) || events[len(events)-1].FinalText != "All done" {
		t.Fatalf("reasoning event order or final text = %#v", events)
	}
}

func TestEngineReasoningStreamingFallbackStartsNewAttempt(t *testing.T) {
	var events []RunEvent
	client := &reasoningStreamingTestClient{streamReasoning: func(
		_ context.Context, model string, _ []conversation.Message, _ []ToolDefinition,
		onDelta func(string), onReasoning func(string),
	) (ModelClientResult, error) {
		onReasoning(model + " reasoning")
		if model == "first" {
			return assistantResult("incomplete"), errors.New("stream interrupted")
		}
		onDelta("complete")
		return assistantResult("complete"), nil
	}}
	got, err := NewEngine(client, nil, []string{"first", "second"}).Run(
		context.Background(), EngineRequest{Observer: RunObserverFunc(
			func(_ context.Context, event RunEvent) { events = append(events, event) },
		)},
	)
	if err != nil || got.FinalText != "complete" || len(got.Messages) != 1 {
		t.Fatalf("reasoning fallback = %#v, %v", got, err)
	}
	if len(events) != 5 || events[1].Type != RunEventModelReasoningDelta ||
		events[2].Type != RunEventModelTurnStarted || events[2].ModelRef != "second" ||
		events[3].Type != RunEventModelReasoningDelta || events[4].Type != RunEventModelTurnDelta {
		t.Fatalf("reasoning fallback events = %#v", events)
	}
}

func TestLoopReasoningCancellationStopsAllDeltasAndPersistence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	client := &reasoningStreamingTestClient{streamReasoning: func(
		ctx context.Context, _ string, _ []conversation.Message, _ []ToolDefinition,
		onDelta func(string), onReasoning func(string),
	) (ModelClientResult, error) {
		calls++
		onReasoning("partial reasoning")
		onReasoning("discarded reasoning")
		onDelta("discarded content")
		return assistantResult("discarded content"), ctx.Err()
	}}
	store := &fakeConversationStore{}
	loop := NewLoop(client, nil, []string{"first", "second"}, DefaultSystemPrompt, store, 3)
	var events []RunEvent
	_, err := loop.Reply(ctx, userTextMessage("hello"), RunObserverFunc(
		func(_ context.Context, event RunEvent) {
			events = append(events, event)
			if event.Type == RunEventModelReasoningDelta {
				cancel()
			}
		},
	))
	if !errors.Is(err, context.Canceled) || calls != 1 || store.appendCalls != 0 ||
		len(events) != 4 || events[3].Type != RunEventRunFailed {
		t.Fatalf("reasoning cancellation: err=%v calls=%d persisted=%d events=%#v",
			err, calls, store.appendCalls, events)
	}
}

func TestLoopStreamingPreservesResultsAndOrdersEvents(t *testing.T) {
	toolResult := toolCallResult("call-1", "read", `{}`)
	toolResult.Messages[0].Parts = append(
		[]conversation.Part{conversation.Text("Checking", "")},
		toolResult.Messages[0].Parts...)
	results := []ModelClientResult{toolResult, assistantResult("All done")}
	registry, err := NewToolRegistry(&testTool{
		def: ToolDefinition{Name: "read"},
		run: func(context.Context, string) (string, error) { return "file contents", nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	batchStore := &fakeConversationStore{}
	input := userTextMessage("hello")
	input.UserTemporal = &conversation.UserTemporalMetadata{
		TimeLocal: time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC),
	}
	batch := NewLoop(
		&fakeModelClient{results: append([]ModelClientResult(nil), results...)},
		registry,
		[]string{"model"},
		DefaultSystemPrompt,
		batchStore,
		3,
	)
	want, err := batch.Reply(context.Background(), input, nil)
	if err != nil {
		t.Fatal(err)
	}

	var events []RunEvent
	turn := 0
	client := &streamingTestClient{stream: func(
		ctx context.Context, model string, _ []conversation.Message, tools []ToolDefinition, onDelta func(string),
	) (ModelClientResult, error) {
		if model != "model" || len(tools) != 1 {
			t.Fatalf("request model=%q tools=%v", model, tools)
		}
		before := len(events)
		onDelta("")
		if len(events) != before {
			t.Fatal("empty delta was emitted")
		}
		fragments := [][]string{{"Check", "ing"}, {"All", " ", "done"}}[turn]
		for _, fragment := range fragments {
			onDelta(fragment)
			last := events[len(events)-1]
			if last.Type != RunEventModelTurnDelta || last.Delta != fragment ||
				last.Turn != turn || last.ModelRef != model || last.At.IsZero() {
				t.Fatalf("delta was not observed synchronously: %#v", last)
			}
		}
		result := results[turn]
		turn++
		return result, ctx.Err()
	}}
	streamStore := &fakeConversationStore{}
	loop := NewLoop(client, registry, []string{"model"}, DefaultSystemPrompt, streamStore, 3)
	got, err := loop.Reply(context.Background(), input, RunObserverFunc(
		func(_ context.Context, event RunEvent) { events = append(events, event) },
	))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) ||
		!reflect.DeepEqual(streamStore.lastAppend, batchStore.lastAppend) {
		t.Fatalf("stream changed final reply or transcript: got %#v, want %#v", got, want)
	}
	wantTypes := []RunEventType{
		RunEventRunStarted, RunEventModelTurnStarted, RunEventModelTurnDelta, RunEventModelTurnDelta,
		RunEventToolStarted, RunEventToolFinished, RunEventModelTurnStarted,
		RunEventModelTurnDelta, RunEventModelTurnDelta, RunEventModelTurnDelta, RunEventRunFinished,
	}
	var gotTypes []RunEventType
	for _, event := range events {
		gotTypes = append(gotTypes, event.Type)
	}
	if !reflect.DeepEqual(gotTypes, wantTypes) {
		t.Fatalf("event order = %v, want %v", gotTypes, wantTypes)
	}
	if events[len(events)-1].FinalText != want.Text {
		t.Fatalf("final event text = %q, want %q", events[len(events)-1].FinalText, want.Text)
	}
}

func TestEngineStreamingFallbackDiscardsFailedResult(t *testing.T) {
	var events []RunEvent
	client := &streamingTestClient{stream: func(
		_ context.Context, model string, _ []conversation.Message, _ []ToolDefinition, onDelta func(string),
	) (ModelClientResult, error) {
		if model == "first" {
			onDelta("incomplete")
			return assistantResult("incomplete"), errors.New("stream interrupted")
		}
		onDelta("complete")
		return assistantResult("complete"), nil
	}}
	engine := NewEngine(client, nil, []string{"first", "second"})
	got, err := engine.Run(context.Background(), EngineRequest{Observer: RunObserverFunc(
		func(_ context.Context, event RunEvent) { events = append(events, event) },
	)})
	if err != nil {
		t.Fatal(err)
	}
	if got.FinalText != "complete" || len(got.Messages) != 1 ||
		messageText(got.Messages[0]) != "complete" {
		t.Fatalf("failed attempt leaked into result: %#v", got)
	}
	if len(events) != 4 || events[2].Type != RunEventModelTurnStarted ||
		events[2].ModelRef != "second" ||
		events[3].Delta != "complete" ||
		events[2].Turn != events[0].Turn {
		t.Fatalf("fallback attempt events = %#v", events)
	}
}

func TestLoopStreamingCancellationStopsFallbackAndPersistence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	client := &streamingTestClient{stream: func(
		ctx context.Context, _ string, _ []conversation.Message, _ []ToolDefinition, onDelta func(string),
	) (ModelClientResult, error) {
		calls++
		onDelta("partial")
		onDelta("discarded after cancellation")
		return assistantResult("partial"), ctx.Err()
	}}
	store := &fakeConversationStore{}
	loop := NewLoop(client, nil, []string{"first", "second"}, DefaultSystemPrompt, store, 3)
	var events []RunEvent
	_, err := loop.Reply(
		ctx,
		userTextMessage("hello"),
		RunObserverFunc(func(_ context.Context, event RunEvent) {
			events = append(events, event)
			if event.Type == RunEventModelTurnDelta {
				cancel()
			}
		}),
	)
	if !errors.Is(err, context.Canceled) || calls != 1 || store.appendCalls != 0 {
		t.Fatalf("canceled run: err=%v calls=%d persisted=%d", err, calls, store.appendCalls)
	}
	if len(events) != 4 || events[3].Type != RunEventRunFailed {
		t.Fatalf("cancellation events = %#v", events)
	}
}

func TestEngineWithoutObserverUsesBatchCompletion(t *testing.T) {
	client := &streamingTestClient{
		results: []ModelClientResult{assistantResult("batch")},
		stream: func(context.Context, string, []conversation.Message, []ToolDefinition, func(string)) (ModelClientResult, error) {
			t.Fatal("unobserved run should use Complete")
			return ModelClientResult{}, nil
		},
	}
	got, err := NewEngine(client, nil, []string{"model"}).Run(context.Background(), EngineRequest{})
	if err != nil || got.FinalText != "batch" {
		t.Fatalf("unobserved run = %#v, %v", got, err)
	}
}

func TestEngineCancellationPreventsFurtherToolSideEffects(t *testing.T) {
	for _, cancelOnStart := range []bool{false, true} {
		name := "during tool"
		if cancelOnStart {
			name = "before tool"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			registry, err := NewToolRegistry(&testTool{
				def: ToolDefinition{Name: "mutate"},
				run: func(context.Context, string) (string, error) {
					// Deliberately ignores ctx like state-changing local tools. The
					// engine must prevent dispatching subsequent calls after Stop.
					calls++
					cancel()
					return "updated", nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			result := toolCallResult("first", "mutate", `{}`)
			result.Messages[0].Parts = append(
				result.Messages[0].Parts,
				conversation.ToolCall("second", "mutate", `{}`),
			)
			engine := NewEngine(
				&fakeModelClient{results: []ModelClientResult{result}},
				registry,
				[]string{"model"},
			)
			engine.SetMaxTurns(1)
			_, err = engine.Run(ctx, EngineRequest{UseTools: true, Observer: RunObserverFunc(
				func(_ context.Context, event RunEvent) {
					if cancelOnStart && event.Type == RunEventToolStarted {
						cancel()
					}
				},
			)})
			wantCalls := 1
			if cancelOnStart {
				wantCalls = 0
			}
			if !errors.Is(err, context.Canceled) || calls != wantCalls {
				t.Fatalf("canceled tool run: err=%v calls=%d want=%d", err, calls, wantCalls)
			}
			var stopErr *StopError
			if errors.As(err, &stopErr) {
				t.Fatalf("cancellation became a persistable turn-limit error: %v", stopErr)
			}
		})
	}
}
