package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RuntimeInfo describes service-owned runtime metadata exposed over gRPC.
type RuntimeInfo struct {
	ServiceVersion       string
	AdvertiseProxyURL    string
	NoProxy              string
	SetLowercaseProxyEnv bool
	CACertPEM            []byte
	EnvValues            map[string]string
	PolicyRevision       string
	TakeRefusals         func(string, bool) []*proxypb.Refusal
	OpenTokenSession     func(string, chan<- *proxypb.Refusal) func()
	Shutdown             <-chan struct{}
}

// GRPCServer implements the proxy admin API.
type GRPCServer struct {
	proxypb.UnimplementedProxyServiceServer

	info RuntimeInfo
}

// NewGRPCServer constructs a proxy admin service implementation.
func NewGRPCServer(info RuntimeInfo) (*GRPCServer, error) {
	info.ServiceVersion = strings.TrimSpace(info.ServiceVersion)
	if info.ServiceVersion == "" {
		info.ServiceVersion = "dev"
	}
	info.AdvertiseProxyURL = strings.TrimSpace(info.AdvertiseProxyURL)
	if info.AdvertiseProxyURL == "" {
		return nil, fmt.Errorf("advertise proxy URL is required")
	}
	info.EnvValues = cloneStringMap(info.EnvValues)
	info.CACertPEM = append([]byte(nil), info.CACertPEM...)
	return &GRPCServer{info: info}, nil
}

// Register attaches the service to one gRPC server.
func (s *GRPCServer) Register(server grpc.ServiceRegistrar) {
	proxypb.RegisterProxyServiceServer(server, s)
}

// GetRuntimeInfo reports runtime metadata and derived proxy values.
func (s *GRPCServer) GetRuntimeInfo(
	context.Context,
	*proxypb.GetRuntimeInfoRequest,
) (*proxypb.GetRuntimeInfoResponse, error) {
	return &proxypb.GetRuntimeInfoResponse{
		ServiceVersion:       s.info.ServiceVersion,
		AdvertiseProxyUrl:    s.info.AdvertiseProxyURL,
		NoProxy:              s.info.NoProxy,
		SetLowercaseProxyEnv: s.info.SetLowercaseProxyEnv,
		CaCertPem:            append([]byte(nil), s.info.CACertPEM...),
		EnvValues:            cloneStringMap(s.info.EnvValues),
		PolicyRevision:       s.info.PolicyRevision,
		Capabilities: []*proxypb.RuntimeCapability{
			{Name: "mitm", Enabled: true},
			{Name: "env_placeholders", Enabled: true},
			{Name: "persistent_ca", Enabled: true},
			{Name: proxytrace.Capability, Enabled: s.info.TakeRefusals != nil},
			{Name: proxytrace.TokenSessions, Enabled: s.info.OpenTokenSession != nil},
		},
	}, nil
}

// OpenTokenSession binds the token cache to the lifetime of an exec admin stream.
func (s *GRPCServer) OpenTokenSession(
	req *proxypb.OpenTokenSessionRequest,
	stream grpc.ServerStreamingServer[proxypb.OpenTokenSessionResponse],
) error {
	if !proxytrace.ValidToken(req.GetTraceToken()) {
		return status.Error(codes.InvalidArgument, "invalid trace token")
	}
	if s.info.OpenTokenSession == nil {
		return status.Error(codes.FailedPrecondition, "response tokens disabled")
	}
	updates := make(chan *proxypb.Refusal, 128)
	closeSession := s.info.OpenTokenSession(req.GetTraceToken(), updates)
	if closeSession == nil {
		return status.Error(codes.ResourceExhausted, "token session unavailable")
	}
	defer closeSession()
	if err := stream.Send(&proxypb.OpenTokenSessionResponse{}); err != nil {
		return err
	}
	for {
		select {
		case <-stream.Context().Done():
			return nil
		case <-s.info.Shutdown:
			return nil
		case update := <-updates:
			if err := stream.Send(&proxypb.OpenTokenSessionResponse{ApprovalChanged: update}); err != nil {
				return err
			}
		}
	}
}

// TakeRefusals returns proxy diagnostics associated with one command.
func (s *GRPCServer) TakeRefusals(
	_ context.Context,
	req *proxypb.TakeRefusalsRequest,
) (*proxypb.TakeRefusalsResponse, error) {
	if !proxytrace.ValidToken(req.GetTraceToken()) {
		return nil, status.Error(codes.InvalidArgument, "invalid trace token")
	}
	if s.info.TakeRefusals == nil {
		return &proxypb.TakeRefusalsResponse{}, nil
	}
	return &proxypb.TakeRefusalsResponse{
		Refusals: s.info.TakeRefusals(req.GetTraceToken(), req.GetCommandFinished()),
	}, nil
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
