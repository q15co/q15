package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/q15co/q15/libs/exec-contract/execpb"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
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

func (m *Manager) sessionProxyRefusals(trace string) []*execpb.ProxyRefusal {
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
	result := make([]*execpb.ProxyRefusal, 0, len(refusals))
	for _, refusal := range refusals {
		result = append(result, &execpb.ProxyRefusal{
			Destination: refusal.GetDestination(),
			Code:        refusal.GetCode(),
			Rule:        refusal.GetRule(),
			ApprovalId:  refusal.GetApprovalId(),
		})
	}
	return result
}
