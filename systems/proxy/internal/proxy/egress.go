package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

const refusalHeader = "X-Q15-Proxy-Error"
const egressBlockHeader = "X-Q15-Egress-Block"

type clientConnKey struct{}

type destination struct {
	host string
	port uint16
}

func (d destination) String() string {
	return net.JoinHostPort(d.host, strconv.Itoa(int(d.port)))
}

func parseDestination(authority string, defaultPort uint16) (destination, error) {
	rawHost, rawPort, err := net.SplitHostPort(authority)
	port := uint64(defaultPort)
	if err == nil {
		port, err = strconv.ParseUint(rawPort, 10, 16)
		if err != nil || port == 0 {
			return destination{}, fmt.Errorf("invalid destination port")
		}
	} else {
		rawHost = authority
		if strings.HasPrefix(rawHost, "[") && strings.HasSuffix(rawHost, "]") {
			rawHost = rawHost[1 : len(rawHost)-1]
		} else if strings.ContainsRune(rawHost, ':') {
			return destination{}, fmt.Errorf("invalid destination authority")
		}
	}
	host, err := policy.CanonicalDestinationHost(rawHost)
	if err != nil {
		return destination{}, err
	}
	return destination{host: host, port: uint16(port)}, nil
}

func (s *Server) denyRule(target destination) string {
	_, suffix, hasSubdomain := strings.Cut(target.host, ".")
	_, ipErr := netip.ParseAddr(target.host)
	wildcard := ""
	if hasSubdomain && ipErr != nil {
		wildcard = "*." + suffix
	}
	for _, rule := range s.egress.Deny {
		if !slices.Contains(rule.Ports, target.port) {
			continue
		}
		for _, host := range rule.MatchHosts {
			if host == target.host || host == wildcard {
				return rule.Name
			}
		}
	}
	return ""
}

func (s *Server) handleConnect(
	authority string,
	ctx *goproxy.ProxyCtx,
) (*goproxy.ConnectAction, string) {
	req := ctx.Req
	state := requestEgressState(ctx, req)
	target, err := parseDestination(authority, 443)
	if err != nil {
		ctx.Resp = invalidDestination(req)
		return goproxy.RejectConnect, authority
	}
	if rule := s.denyRule(target); rule != "" {
		ctx.Resp = s.refuse(req, state, target, rule)
		return goproxy.RejectConnect, authority
	}
	authority = connectAuthority(authority, target)
	req.Host = authority
	for _, rule := range s.egress.Tunnel {
		if rule.Host == target.host && rule.Port == target.port {
			logAccess(req.Context(), req.Method, target, "tunnel", rule.Name)
			ctx.Dialer = tunnelDialer(target, rule.Name)
			return goproxy.OkConnect, authority
		}
	}
	logAccess(req.Context(), req.Method, target, "allow", "")
	return s.mitmAction, authority
}

func connectAuthority(raw string, target destination) string {
	host, _, err := net.SplitHostPort(raw)
	if err != nil {
		host = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
	}
	// Retain the DNS root dot so the resolver uses the operator's absolute name.
	if strings.HasSuffix(host, ".") {
		return net.JoinHostPort(target.host+".", strconv.Itoa(int(target.port)))
	}
	return target.String()
}

type egressRequest struct {
	trace       string
	injected    []string
	approval    *pendingRequest
	tunneled    bool
	tokens      *tokenExchange
	clientConn  net.Conn
	refused     bool
	bodyBlocked bool
}

func requestEgressState(ctx *goproxy.ProxyCtx, req *http.Request) *egressRequest {
	state := &egressRequest{}
	if connect, ok := ctx.UserData.(*egressRequest); ok {
		state.trace = connect.trace
		state.clientConn = connect.clientConn
		state.tunneled = true
	} else {
		state.trace = proxytrace.FromAuthorization(req.Header.Get("Proxy-Authorization"))
		state.clientConn, _ = req.Context().Value(clientConnKey{}).(net.Conn)
	}
	req.Header.Del("Proxy-Authorization")
	ctx.UserData = state
	return state
}

func (s *Server) refuse(
	req *http.Request,
	state *egressRequest,
	target destination,
	rule string,
) *http.Response {
	logAccess(req.Context(), req.Method, target, "deny", rule)
	state.refused = true
	if state.trace != "" {
		s.refusals.record(state.trace, &proxypb.Refusal{
			Destination: target.String(),
			Rule:        rule,
			Code:        proxytrace.DestinationDenied,
		})
	}
	resp := proxyResponse(req, http.StatusForbidden, fmt.Sprintf(
		"q15-proxy blocked %s because it matched egress deny rule %q. Review or narrow that rule to permit this destination.\n",
		target,
		rule,
	))
	resp.Header.Set(refusalHeader, proxytrace.DestinationDenied)
	return resp
}

func blockScannedRequest(
	req *http.Request,
	state *egressRequest,
	target destination,
	scan scanResult,
) *http.Response {
	method := req.Method
	if scan.location == "method" {
		method = "[redacted]"
	}
	logAccess(req.Context(), method, target, "deny", "", scan.logAttrs()...)
	state.bodyBlocked = true
	resp := proxyResponse(
		req,
		http.StatusForbidden,
		"q15-proxy blocked the request: "+scan.reason+"\n",
	)
	resp.Header.Set(egressBlockHeader, scan.reason)
	if scan.bodyIncomplete {
		resp.Close = true
		resp.Header.Set("Connection", "close")
		if state.clientConn != nil {
			// The MITM handler closes the original body after writing the response.
			// Stop that close from draining an unbounded upload from the socket.
			_ = state.clientConn.SetReadDeadline(time.Now())
		}
	}
	return resp
}

func invalidDestination(req *http.Request) *http.Response {
	slog.Warn("proxy request rejected", "method", req.Method, "reason", "invalid_destination")
	return proxyResponse(req, http.StatusBadRequest, "q15-proxy received an invalid destination\n")
}

func proxyResponse(req *http.Request, status int, body string) *http.Response {
	resp := goproxy.NewResponse(req, "text/plain; charset=utf-8", status, body)
	resp.Status = strconv.Itoa(status) + " " + http.StatusText(status)
	resp.TransferEncoding = nil
	resp.Header.Set("Cache-Control", "no-store")
	return resp
}

func logAccess(
	ctx context.Context,
	method string,
	target destination,
	action, rule string,
	details ...slog.Attr,
) {
	attrs := []slog.Attr{
		slog.String(
			"method",
			method,
		), slog.String("host", target.host), slog.Int("port", int(target.port)),
		slog.String("action", action), slog.String("rule", rule),
	}
	slog.LogAttrs(
		ctx,
		slog.LevelInfo,
		"proxy egress decision",
		append(attrs, details...)...)
}

func roundTripUpstream(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Response, error) {
	state, _ := ctx.UserData.(*egressRequest)
	if state != nil && state.approval != nil && !state.connected(req) {
		state.approval.finish("expired", 0)
		return proxyResponse(req, http.StatusForbidden, "q15-proxy approval expired.\n"), nil
	}
	if state != nil && state.tokens != nil && !state.tokens.active() {
		state.approval.finish("blocked", 0)
		return proxyResponse(
			req,
			http.StatusForbidden,
			"q15-proxy temporary credential expired.\n",
		), nil
	}
	resp, err := ctx.Proxy.Tr.RoundTrip(req)
	if state != nil {
		if err != nil {
			state.approval.finish("delivery_unknown", 0)
		} else {
			state.approval.finish("sent", resp.StatusCode)
		}
	}
	if err != nil {
		return proxyResponse(
			req,
			http.StatusBadGateway,
			"q15-proxy could not reach the upstream destination\n",
		), nil
	}
	if state != nil && len(state.injected) != 0 {
		resp = guardResponse(req, resp, state.injected)
	}
	if state != nil && state.tokens != nil && state.tokens.binding.issuer != nil {
		resp = state.tokens.rewriteResponse(req, resp)
	}
	return resp, nil
}
