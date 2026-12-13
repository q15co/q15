// Package app wires the q15-exec runtime into the gRPC server.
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

	"github.com/q15co/q15/systems/exec/internal/service"
	"google.golang.org/grpc"
)

const (
	defaultListenAddr     = ":50051"
	defaultProxyAdminAddr = "q15-proxy:50052"
	defaultVersion        = "dev"
	runtimeWorkspaceDir   = "/workspace"
	runtimeMemoryDir      = "/memory"
	runtimeMediaDir       = "/media"
	runtimeSkillsDir      = "/skills"
)

// Run validates args and starts the q15-exec runtime.
func Run(args []string) error {
	if err := validateArgs(args); err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	return Serve(ctx, Settings{
		ListenAddr:             defaultListenAddr,
		ServiceVersion:         defaultVersion,
		ProxyAdminAddress:      defaultProxyAdminAddr,
		Executor:               service.NixShellExecutor{},
		RequireIsolatedNetwork: true,
	})
}

func validateArgs(args []string) error {
	if len(args) == 0 {
		return nil
	}
	return errors.New("q15-exec accepts no arguments")
}

// Settings configures one gRPC server process.
type Settings struct {
	ListenAddr             string
	ServiceVersion         string
	ProxyAdminAddress      string
	Executor               service.Executor
	RequireIsolatedNetwork bool
}

// Serve starts the gRPC service and blocks until the context is canceled.
func Serve(ctx context.Context, cfg Settings) error {
	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	if cfg.ListenAddr == "" {
		return errors.New("listen address is required")
	}
	if cfg.RequireIsolatedNetwork {
		if strings.TrimSpace(cfg.ProxyAdminAddress) == "" {
			return errors.New(
				"proxy admin address is required when isolated network mode is enabled",
			)
		}
		if err := verifyIsolatedNetwork(defaultIPv4RoutePath, defaultIPv6RoutePath); err != nil {
			return err
		}
	}
	if cfg.Executor == nil {
		cfg.Executor = service.NixShellExecutor{}
	}
	if cfg.Executor.Type() == "local-nix-shell" {
		if err := bootstrapNixRuntime(); err != nil {
			return err
		}
	}
	floorCommands, err := reportedExecFloorCommands(
		cfg.Executor.Type(),
		execFloorManifestPath,
	)
	if err != nil {
		return err
	}
	proxyProfile, cleanupProxy, err := bootstrapProxyRuntime(ctx, cfg.ProxyAdminAddress)
	if err != nil {
		return err
	}
	defer cleanupProxy()

	manager, err := service.NewManager(service.ManagerConfig{
		DefaultWorkingDir: runtimeWorkspaceDir,
		DefaultEnv:        proxyProfile.Env,
		Executor:          cfg.Executor,
		TakeProxyRefusals: proxyProfile.TakeRefusals,
		OpenTokenSession:  proxyProfile.OpenTokenSession,
	})
	if err != nil {
		return err
	}
	resources := probeRuntimeResources(ctx)
	api, err := service.NewGRPCServer(manager, service.RuntimeInfo{
		ServiceVersion:      cfg.ServiceVersion,
		ExecutorType:        cfg.Executor.Type(),
		WorkspaceDir:        runtimeWorkspaceDir,
		MemoryDir:           runtimeMemoryDir,
		MediaDir:            runtimeMediaDir,
		SkillsDir:           runtimeSkillsDir,
		ProxyEnabled:        proxyProfile.Enabled,
		ProxyPolicyRevision: proxyProfile.PolicyRevision,
		ExecFloorCommands:   floorCommands,
		Resources:           resources,
	})
	if err != nil {
		return err
	}

	network, address := resolveListenTarget(cfg.ListenAddr)
	if network == "unix" {
		_ = os.Remove(address)
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		return fmt.Errorf("listen %s %s: %w", network, address, err)
	}
	defer listener.Close()

	server := grpc.NewServer()
	api.Register(server)

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Serve(listener)
	}()

	select {
	case <-ctx.Done():
		server.GracefulStop()
		return nil
	case err := <-errCh:
		return err
	}
}

func reportedExecFloorCommands(executorType string, manifestPath string) ([]string, error) {
	if executorType != "local-nix-shell" {
		return nil, nil
	}
	return readExecFloorCommands(manifestPath)
}

func resolveListenTarget(value string) (string, string) {
	if strings.HasPrefix(value, "unix://") {
		return "unix", strings.TrimPrefix(value, "unix://")
	}
	return "tcp", value
}
