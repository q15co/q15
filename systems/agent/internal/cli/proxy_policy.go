package cli

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/systems/agent/internal/command"
	"github.com/q15co/q15/systems/agent/internal/stack"
)

func runProxyPolicy(_ context.Context, env command.Env, args []string) error {
	fs := flag.NewFlagSet("proxy-policy", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	name := fs.String(
		"stack",
		stack.DefaultAgentName,
		"the stack name to use in the starter policy",
	)
	check := fs.String("check", "", "validate the proxy policy file at this path")
	if err := fs.Parse(args); err != nil {
		return command.AsUsage(err)
	}
	if fs.NArg() != 0 {
		return command.Usagef("proxy-policy takes no positional arguments")
	}
	if *check != "" {
		return validateProxyPolicy(*check)
	}
	profile := stack.Profile{AgentName: *name}
	data, err := profile.ProxyPolicyYAML()
	if err != nil {
		return err
	}
	_, err = env.Stdout.Write(data)
	return err
}

func validateProxyPolicy(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read proxy policy: %w", err)
	}
	cfg, err := policy.Decode(data)
	if err != nil {
		return fmt.Errorf("decode proxy policy: %w", err)
	}
	return cfg.Validate()
}
