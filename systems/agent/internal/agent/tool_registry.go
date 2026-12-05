package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Registry is an in-memory tool registry keyed by tool name.
type Registry struct {
	definitions []ToolDefinition
	toolsByName map[string]Tool
}

type filteredRegistry struct {
	base        ToolRegistry
	definitions []ToolDefinition
	allowed     map[string]struct{}
}

var _ ToolRegistry = (*Registry)(nil)
var _ ToolRegistry = (*filteredRegistry)(nil)

// NewToolRegistry builds a registry from tool implementations.
// Nil tools are ignored and duplicate or empty names return an error.
func NewToolRegistry(tools ...Tool) (*Registry, error) {
	reg := &Registry{
		definitions: make([]ToolDefinition, 0, len(tools)),
		toolsByName: make(map[string]Tool, len(tools)),
	}

	for i, tool := range tools {
		if tool == nil {
			continue
		}

		def := tool.Definition()
		name := strings.TrimSpace(def.Name)
		if name == "" {
			return nil, fmt.Errorf("tool[%d] has empty name", i)
		}
		def.Name = name

		if _, exists := reg.toolsByName[name]; exists {
			return nil, fmt.Errorf("duplicate tool name %q", name)
		}

		reg.definitions = append(reg.definitions, def)
		reg.toolsByName[name] = tool
	}

	return reg, nil
}

// Definitions returns a defensive copy of registered tool definitions.
func (r *Registry) Definitions() []ToolDefinition {
	if r == nil || len(r.definitions) == 0 {
		return nil
	}
	out := make([]ToolDefinition, len(r.definitions))
	for i, def := range r.definitions {
		out[i] = def
		if len(def.PromptGuidance) > 0 {
			out[i].PromptGuidance = append([]string(nil), def.PromptGuidance...)
		}
	}
	return out
}

// Run executes a single tool call by name.
func (r *Registry) Run(ctx context.Context, call ToolCall) (ToolResult, error) {
	if r == nil {
		return ToolResult{}, fmt.Errorf("no tool registry configured")
	}

	name := strings.TrimSpace(call.Name)
	if name == "" {
		return ToolResult{}, fmt.Errorf("tool call is missing name")
	}

	tool, ok := r.toolsByName[name]
	if !ok {
		return ToolResult{}, fmt.Errorf(
			"unsupported tool: %s (not registered in this runtime)",
			name,
		)
	}
	if structured, ok := tool.(StructuredTool); ok {
		return structured.RunResult(ctx, call.Arguments)
	}

	output, err := tool.Run(ctx, call.Arguments)
	return ToolResult{Output: output}, err
}

// FilterToolRegistry returns a registry view exposing only allowed tool names.
// An empty allowlist exposes no tools.
func FilterToolRegistry(base ToolRegistry, allowed []string) ToolRegistry {
	if base == nil {
		return nil
	}

	allowedSet := normalizeAllowedTools(allowed)
	if len(allowedSet) == 0 {
		return &filteredRegistry{
			base:        base,
			definitions: nil,
			allowed:     map[string]struct{}{},
		}
	}

	definitions := base.Definitions()
	filtered := make([]ToolDefinition, 0, len(definitions))
	for _, def := range definitions {
		name := strings.TrimSpace(def.Name)
		if name == "" {
			continue
		}
		if _, ok := allowedSet[name]; !ok {
			continue
		}
		filtered = append(filtered, def)
	}

	return &filteredRegistry{
		base:        base,
		definitions: filtered,
		allowed:     allowedSet,
	}
}

func filterToolRegistry(base ToolRegistry, allowed []string) ToolRegistry {
	allowedSet := normalizeAllowedTools(allowed)
	if len(allowedSet) == 0 {
		return base
	}
	return FilterToolRegistry(base, allowed)
}

func normalizeAllowedTools(in []string) map[string]struct{} {
	if len(in) == 0 {
		return nil
	}

	out := make(map[string]struct{}, len(in))
	for _, name := range in {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		out[name] = struct{}{}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (r *filteredRegistry) Definitions() []ToolDefinition {
	if r == nil || len(r.definitions) == 0 {
		return nil
	}

	out := make([]ToolDefinition, len(r.definitions))
	for i, def := range r.definitions {
		out[i] = def
		if len(def.PromptGuidance) > 0 {
			out[i].PromptGuidance = append([]string(nil), def.PromptGuidance...)
		}
	}
	return out
}

func (r *filteredRegistry) Run(ctx context.Context, call ToolCall) (ToolResult, error) {
	if r == nil {
		return ToolResult{}, fmt.Errorf("no tool registry configured")
	}

	name := strings.TrimSpace(call.Name)
	if name == "" {
		return ToolResult{}, fmt.Errorf("tool call is missing name")
	}
	if _, ok := r.allowed[name]; !ok {
		return ToolResult{}, fmt.Errorf(
			"unsupported tool: %s (not allowed in this session; allowed: %s)",
			name,
			describeAllowedTools(r),
		)
	}
	return r.base.Run(ctx, call)
}

// describeAllowedTools renders an allowlist for an error message.
//
// A policy rejection and a resolution failure used to produce the same text,
// which made a live "every tool call is unsupported" report impossible to
// diagnose from the event log: the two cases could not be told apart, and the
// computed allowlist was invisible. Naming the allowlist here puts the value
// that decides the rejection into the tool result the model and the operator
// already see.
//
// Only names the base runtime actually registered are callable. The requested
// allowlist (allowed) can contain names no tool provides, so #440's message
// advertised them as "allowed" when they were not (#439). The three real states
// are therefore rendered separately: allowed and registered (callable), allowed
// but unregistered (requested yet unavailable), and none (no callable tools).
func describeAllowedTools(r *filteredRegistry) string {
	if len(r.allowed) == 0 {
		return "none"
	}
	// r.definitions is the allowlist intersected with the base registry, so its
	// names are exactly the callable tools.
	registered := make(map[string]struct{}, len(r.definitions))
	for _, def := range r.definitions {
		registered[strings.TrimSpace(def.Name)] = struct{}{}
	}
	var callable, unregistered []string
	for name := range r.allowed {
		if _, ok := registered[name]; ok {
			callable = append(callable, name)
		} else {
			unregistered = append(unregistered, name)
		}
	}
	sort.Strings(callable)
	sort.Strings(unregistered)
	callableList := "none"
	if len(callable) > 0 {
		callableList = strings.Join(callable, ", ")
	}
	if len(unregistered) == 0 {
		return callableList
	}
	return fmt.Sprintf(
		"%s; requested but not registered: %s",
		callableList, strings.Join(unregistered, ", "),
	)
}
