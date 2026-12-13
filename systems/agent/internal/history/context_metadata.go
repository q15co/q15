package history

import (
	"math"
	"slices"
	"strconv"

	"github.com/q15co/q15/systems/agent/internal/agent"
	"github.com/q15co/q15/systems/agent/internal/buildinfo"
	"github.com/q15co/q15/systems/agent/internal/conversation"
)

func withContextWindow(
	messages []conversation.Message,
	tools []agent.ToolDefinition,
	model agent.ModelContext,
	limit int,
	tail ...conversation.Message,
) ([]conversation.Message, int, error) {
	result := make([]conversation.Message, 0, len(messages)+1+len(tail))
	result = append(result, messages...)
	result = append(result, conversation.CloneMessages(tail)...)
	base, err := agent.RequestEstimatedTokens(result, tools)
	if err != nil {
		return nil, 0, err
	}
	// Reserve the whole standalone note, including its framing, plus slack for
	// digit tokenization. The full request is counted once, without a fixed point.
	allowance, err := agent.RequestEstimatedTokens([]conversation.Message{
		conversation.SystemMessage(renderContextWindow(model, limit, math.MaxInt)),
	}, nil)
	if err != nil {
		return nil, 0, err
	}
	estimate := base + allowance + 64
	// A trailing user message displaces the real request or tool result.
	insertAt := 0
	for insertAt < len(messages) && messages[insertAt].Role == conversation.SystemRole {
		insertAt++
	}
	note := conversation.SystemMessage(renderContextWindow(model, limit, estimate))
	return slices.Insert(result, insertAt, note), estimate, nil
}

func renderContextWindow(model agent.ModelContext, limit, estimate int) string {
	build := buildinfo.Current()
	attributes := map[string]string{
		"git_commit":              build.Commit,
		"source_modified":         build.Modified,
		"build_provenance":        build.Source,
		"model_ref":               model.Ref,
		"estimated_input_tokens":  strconv.Itoa(estimate),
		"working_budget_tokens":   strconv.Itoa(limit),
		"remaining_budget_tokens": strconv.Itoa(max(0, limit-estimate)),
		"model_context_tokens":    "unknown",
		"output_reserve_tokens":   "unknown",
		"safety_reserve_tokens":   "unknown",
		"estimator":               agent.RequestTokenEstimator,
	}
	if model.Ref == "" {
		attributes["model_ref"] = "unknown"
	}
	if model.MaxContextTokens > 0 {
		attributes["model_context_tokens"] = strconv.Itoa(model.MaxContextTokens)
		attributes["output_reserve_tokens"] = strconv.Itoa(outputReserve(model))
		attributes["safety_reserve_tokens"] = strconv.Itoa(max(1, model.MaxContextTokens/20))
	}
	return agent.RenderPromptElement(
		"context_window",
		attributes,
		"Use this budget silently. It excludes the output reserve. This build and model supersede historical values. Mention runtime details only when relevant to the user's request.",
	)
}

func outputReserve(model agent.ModelContext) int {
	reserve := min(8192, model.MaxContextTokens/4)
	if model.MaxOutputTokens > 0 {
		reserve = min(reserve, model.MaxOutputTokens)
	}
	return reserve
}
