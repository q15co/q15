package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/q15co/q15/libs/exec-contract/execpb"
	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func traceProxyEnv(env []string) string {
	var random [16]byte
	_, _ = rand.Read(random[:])
	token := hex.EncodeToString(random[:])
	var configured bool
	for i, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(name) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY":
			proxyURL, err := url.Parse(value)
			if err != nil || proxyURL.Scheme != "http" || proxyURL.Host == "" ||
				proxyURL.User != nil {
				continue
			}
			proxyURL.User = url.UserPassword(proxytrace.Username, token)
			env[i] = name + "=" + proxyURL.String()
			configured = true
		}
	}
	if !configured {
		return ""
	}
	return token
}

func (m *Manager) sessionProxyRefusals(trace string) []*proxypb.Refusal {
	if trace == "" || m.takeProxyRefusals == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	refusals, err := m.takeProxyRefusals(ctx, trace)
	if err != nil {
		slog.Warn("could not retrieve command proxy refusals")
		return nil
	}
	return refusals
}

func (s *managedSession) approvalChanged(update *proxypb.Refusal) {
	if update.GetApprovalId() == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addProxyRefusalLocked(update)
	s.appendEventLocked(&execpb.SessionEvent{
		EventIndex: s.nextEventIndex, OccurredAt: timestamppb.Now(),
		Event: &execpb.SessionEvent_ApprovalChanged{
			ApprovalChanged: &execpb.SessionApprovalChanged{},
		},
	})
}

func (s *managedSession) addProxyRefusalLocked(refusal *proxypb.Refusal) {
	if id := refusal.GetApprovalId(); id != "" {
		for _, prior := range s.proxyRefusals {
			if prior.GetApprovalId() == id {
				return
			}
		}
	}
	if len(s.proxyRefusals) == approval.MaxOutcomeIDs {
		s.proxyRefusals = slices.Delete(s.proxyRefusals, 0, 1)
	}
	s.proxyRefusals = append(s.proxyRefusals, &execpb.ProxyRefusal{
		Destination: refusal.GetDestination(),
		Code:        refusal.GetCode(),
		Rule:        refusal.GetRule(),
		ApprovalId:  refusal.GetApprovalId(),
	})
}
