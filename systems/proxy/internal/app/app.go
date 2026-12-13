// Package app wires process lifecycle into the q15-proxy servers.
package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"github.com/q15co/q15/systems/proxy/internal/config"
	"github.com/q15co/q15/systems/proxy/internal/proxy"
	"github.com/q15co/q15/systems/proxy/internal/service"
	"google.golang.org/grpc"
)

const (
	policyConfigPath = "/etc/q15/proxy/policy.yaml"
)

// Run validates args and starts the q15-proxy runtime.
func Run(args []string) error {
	if err := validateArgs(args); err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	runtime, err := config.LoadRuntime(policyConfigPath)
	if err != nil {
		return err
	}
	return Serve(ctx, runtime)
}

func validateArgs(args []string) error {
	if len(args) == 0 {
		return nil
	}
	return errors.New("q15-proxy accepts no arguments")
}

// Serve starts the proxy data plane and admin control plane.
func Serve(ctx context.Context, runtime config.Runtime) error {
	var reviewer proxy.Reviewer
	if review := runtime.Egress.Decision; review != nil {
		var err error
		reviewer, err = proxy.NewOllamaReviewer(review.Model, runtime.DecisionAPIKey)
		if err != nil {
			return fmt.Errorf("configure egress review: %w", err)
		}
	}
	dataPlane, err := proxy.Start(ctx, proxy.Config{
		ListenAddr:   runtime.ProxyListen,
		StateDir:     runtime.StateDir,
		SecretValues: runtime.SecretValues,
		Rules:        toProxyRules(runtime.Rules),
		Egress:       runtime.Egress,
		Reviewer:     reviewer,
	})
	if err != nil {
		return err
	}

	var takeRefusals func(string) []*proxypb.Refusal
	var openTokenSession func(string) func()
	for _, rule := range runtime.Rules {
		if len(rule.ResponseTokens) > 0 {
			openTokenSession = dataPlane.OpenTokenSession
			break
		}
	}
	if len(runtime.Egress.Deny) > 0 || runtime.Egress.Decision != nil {
		takeRefusals = dataPlane.TakeRefusals
	}
	adminAPI, err := service.NewGRPCServer(service.RuntimeInfo{
		ServiceVersion:       runtime.ServiceVersion,
		AdvertiseProxyURL:    runtime.AdvertiseProxyURL,
		NoProxy:              runtime.NoProxy,
		SetLowercaseProxyEnv: runtime.SetLowercaseProxyEnv,
		CACertPEM:            dataPlane.CACertPEM(),
		EnvValues:            runtime.EnvValues,
		PolicyRevision:       runtime.PolicyRevision,
		TakeRefusals:         takeRefusals,
		OpenTokenSession:     openTokenSession,
		Shutdown:             ctx.Done(),
	})
	if err != nil {
		shutdownCtx, cancel := context.WithCancel(context.Background())
		_ = dataPlane.Stop(shutdownCtx)
		cancel()
		return err
	}

	network, address := resolveListenTarget(runtime.AdminListen)
	if network == "unix" {
		_ = os.Remove(address)
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		shutdownCtx, cancel := context.WithCancel(context.Background())
		_ = dataPlane.Stop(shutdownCtx)
		cancel()
		return fmt.Errorf("listen %s %s: %w", network, address, err)
	}
	defer listener.Close()

	server := grpc.NewServer()
	adminAPI.Register(server)

	errCh := make(chan error, 3)
	if runtime.Egress.Decision != nil && runtime.Egress.Decision.Mode == policy.DecisionEnforce {
		closeApproval, err := startApprovalSocket(
			ctx,
			approval.SocketPath,
			dataPlane.EgressApproval,
			dataPlane.ApprovalOutcomes,
			dataPlane.WatchApprovalUnread,
			errCh,
		)
		if err != nil {
			_ = dataPlane.Stop(ctx)
			return fmt.Errorf("start egress approval socket: %w", err)
		}
		defer closeApproval()
	}
	go func() {
		errCh <- server.Serve(listener)
	}()
	go func() {
		if proxyErr, ok := <-dataPlane.Errors(); ok && proxyErr != nil {
			errCh <- proxyErr
		}
	}()

	select {
	case <-ctx.Done():
		server.GracefulStop()
		return dataPlane.Stop(context.Background())
	case err := <-errCh:
		server.Stop()
		shutdownCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_ = dataPlane.Stop(shutdownCtx)
		return err
	}
}

func resolveListenTarget(value string) (string, string) {
	if strings.HasPrefix(value, "unix://") {
		return "unix", strings.TrimPrefix(value, "unix://")
	}
	return "tcp", value
}

func toProxyRules(rules []config.ProxyRule) []proxy.Rule {
	if len(rules) == 0 {
		return nil
	}
	out := make([]proxy.Rule, 0, len(rules))
	for _, rule := range rules {
		out = append(out, proxy.Rule{
			Name:               rule.Name,
			MatchHosts:         append([]string(nil), rule.MatchHosts...),
			MatchPathPrefixes:  append([]string(nil), rule.MatchPathPrefixes...),
			ResponseTokens:     rule.ResponseTokens,
			SetHeader:          cloneStringMap(rule.SetHeader),
			SetBasicAuth:       cloneBasicAuth(rule.SetBasicAuth),
			ReplacePlaceholder: clonePlaceholderReplacements(rule.ReplacePlaceholder),
		})
	}
	return out
}

func cloneStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		out[k] = v
	}
	return out
}

func cloneBasicAuth(value *config.ProxyBasicAuth) *proxy.BasicAuth {
	if value == nil {
		return nil
	}
	return &proxy.BasicAuth{
		Username: value.Username,
		Secret:   value.Secret,
	}
}

func clonePlaceholderReplacements(
	values []config.ProxyPlaceholderReplacement,
) []proxy.PlaceholderReplacement {
	if len(values) == 0 {
		return nil
	}
	out := make([]proxy.PlaceholderReplacement, 0, len(values))
	for _, value := range values {
		out = append(out, proxy.PlaceholderReplacement{
			Placeholder: value.Placeholder,
			Secret:      value.Secret,
			In:          append([]string(nil), value.In...),
			Header:      value.Header,
		})
	}
	return out
}
