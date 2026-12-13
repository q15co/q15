package service

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func TestGRPCServerReturnsRuntimeInfo(t *testing.T) {
	t.Parallel()

	const trace = "ad3f6400ad3f6400ad3f6400ad3f6400"
	revoked := make(chan struct{})
	api, err := NewGRPCServer(RuntimeInfo{
		ServiceVersion:       "test",
		AdvertiseProxyURL:    "http://proxy:18080",
		NoProxy:              "localhost,127.0.0.1",
		SetLowercaseProxyEnv: true,
		CACertPEM:            []byte("cert"),
		EnvValues:            map[string]string{"GH_TOKEN": "__Q15_PROXY_ENV_test__"},
		PolicyRevision:       "rev-123",
		OpenTokenSession: func(token string, updates chan<- *proxypb.Refusal) func() {
			if token != trace {
				return nil
			}
			updates <- &proxypb.Refusal{ApprovalId: "test-hold"}
			return func() { close(revoked) }
		},
	})
	if err != nil {
		t.Fatalf("NewGRPCServer() error = %v", err)
	}

	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	api.Register(server)
	go func() {
		_ = server.Serve(listener)
	}()
	defer server.Stop()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return listener.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient() error = %v", err)
	}
	defer conn.Close()

	client := proxypb.NewProxyServiceClient(conn)
	info, err := client.GetRuntimeInfo(context.Background(), &proxypb.GetRuntimeInfoRequest{})
	if err != nil {
		t.Fatalf("GetRuntimeInfo() error = %v", err)
	}
	if got := info.GetAdvertiseProxyUrl(); got != "http://proxy:18080" {
		t.Fatalf("unexpected advertise proxy url: %q", got)
	}
	if !info.GetSetLowercaseProxyEnv() {
		t.Fatalf("expected lowercase proxy env to be enabled")
	}
	if got := info.GetEnvValues()["GH_TOKEN"]; got != "__Q15_PROXY_ENV_test__" {
		t.Fatalf("unexpected GH_TOKEN placeholder: %q", got)
	}
	if got := info.GetPolicyRevision(); got != "rev-123" {
		t.Fatalf("unexpected policy revision: %q", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream, err := client.OpenTokenSession(ctx, &proxypb.OpenTokenSessionRequest{TraceToken: trace})
	if err != nil {
		t.Fatal(err)
	}
	if ack, err := stream.Recv(); err != nil || ack.GetApprovalChanged() != nil {
		t.Fatalf("registration = %v, %v", ack, err)
	}
	if update, err := stream.Recv(); err != nil ||
		update.GetApprovalChanged().GetApprovalId() != "test-hold" {
		t.Fatalf("hold notification = %v, %v", update, err)
	}
	select {
	case <-revoked:
		t.Fatal("session ended before the command")
	default:
	}
	cancel()
	select {
	case <-revoked:
	case <-time.After(2 * time.Second):
		t.Fatal("command cancellation did not revoke the token session")
	}
}

func TestGRPCServerClonesRuntimeValues(t *testing.T) {
	t.Parallel()

	values := map[string]string{"GH_TOKEN": "__Q15_PROXY_ENV_test__"}
	api, err := NewGRPCServer(RuntimeInfo{
		ServiceVersion:    "test",
		AdvertiseProxyURL: "http://proxy:18080",
		EnvValues:         values,
	})
	if err != nil {
		t.Fatalf("NewGRPCServer() error = %v", err)
	}

	values["GH_TOKEN"] = "mutated"

	resp, err := api.GetRuntimeInfo(context.Background(), &proxypb.GetRuntimeInfoRequest{})
	if err != nil {
		t.Fatalf("GetRuntimeInfo() error = %v", err)
	}
	if got := resp.GetEnvValues()["GH_TOKEN"]; got != "__Q15_PROXY_ENV_test__" {
		t.Fatalf("expected cloned env map contents in response, got %q", got)
	}
}

func TestGRPCServerRejectsMissingAdvertiseProxyURL(t *testing.T) {
	t.Parallel()

	if _, err := NewGRPCServer(RuntimeInfo{}); err == nil {
		t.Fatalf("expected error")
	}
}
