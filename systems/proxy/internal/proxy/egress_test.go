package proxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

func TestEgressDefaultMITMWithEmptyRules(t *testing.T) {
	const path = "/nix-store/cache-object.nar.xz"
	const payload = "request body"
	upstream := httptest.NewTLSServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if r.Method != http.MethodPost || r.URL.Path != path || string(body) != payload ||
				err != nil {
				t.Errorf(
					"upstream request = %s %s, body = %q, error = %v",
					r.Method,
					r.URL.Path,
					body,
					err,
				)
			}
			_, _ = w.Write(body)
		}),
	)
	t.Cleanup(upstream.Close)
	// Give the proxy upstream trust while the client trusts only the proxy CA.
	defaultTransport := http.DefaultTransport
	http.DefaultTransport = upstream.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = defaultTransport })

	server, err := startTestProxy(t.Context(), t, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if len(server.compiledRules) != 0 || len(server.egress.Deny) != 0 ||
		len(server.egress.Tunnel) != 0 {
		t.Fatal("expected an empty rule set")
	}
	client := newMITMProxyClient(t, server)
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Post(upstream.URL+path, "text/plain", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != payload || err != nil {
		t.Fatalf("response = %s, body = %q, error = %v", resp.Status, body, err)
	}
}

func TestEgressReviewPrecedesCredentialInjection(t *testing.T) {
	log := captureScanLog(t)
	const (
		pathSecret      = "client-path-secret"
		placeholder     = "client-placeholder"
		secret          = "injected-path-secret-value"
		payload         = "body-secret café"
		query           = "query-secret"
		originalQuery   = query + placeholder
		cookie          = "session=managed-cookie"
		authPlaceholder = "authorization-placeholder"
		authSecret      = "injected-authorization-value"
		apiPlaceholder  = "client-api-placeholder"
		apiKey          = "managed-api-key"
		incomingPath    = "/" + pathSecret + "/" + placeholder + ".narinfo"
		rewritten       = "/" + pathSecret + "/" + secret + ".narinfo"
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != payload || r.URL.Path != rewritten ||
			r.URL.RawQuery != "token="+query+secret || r.Header.Get("Cookie") != cookie ||
			r.Header.Get("Authorization") != "Bearer "+authSecret ||
			r.Header.Get("X-API-Key") != apiKey || r.Header.Get("X-Client-Tag") != "fixture-tag" ||
			r.Header.Get("X-Client-Connection") != "" {
			t.Error("upstream did not receive the expected request")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(upstream.Close)
	host, port := targetHostPort(t, upstream.Listener.Addr())
	var reviews atomic.Int32
	server, err := startTestProxy(t.Context(), t, Config{
		Egress: policy.Egress{
			MaxBodyBytes: int64(len(payload)),
			Decision:     &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
		},
		Reviewer: reviewerFunc(func(_ context.Context, input ReviewInput) (ReviewResult, error) {
			reviews.Add(1)
			if input.Host != host || input.Port != port ||
				input.Path != "/"+pathSecret+"/[managed credential].narinfo" ||
				input.Query.Get(
					"token",
				) != "[managed credential]" || input.BodyText != payload ||
				input.Headers.Get("X-Client-Tag") != "fixture-tag" ||
				input.Headers.Get("X-Client-Connection") != "" {
				t.Error("reviewer did not receive the request before credential injection")
			}
			encoded, err := json.Marshal(input)
			if err != nil {
				return ReviewResult{}, err
			}
			for _, value := range []string{placeholder, secret, cookie, authPlaceholder, authSecret, apiPlaceholder, apiKey} {
				if strings.Contains(string(encoded), value) {
					t.Error("decision input includes a proxy credential or request header value")
				}
			}
			return ReviewResult{Recommendation: ReviewAllow}, nil
		}),
		SecretValues: map[string]string{"path": secret, "auth": authSecret, "api": apiKey},
		Rules: []Rule{{
			MatchHosts: []string{host},
			SetHeader:  map[string]string{"Cookie": cookie},
			ReplacePlaceholder: []PlaceholderReplacement{{
				Placeholder: placeholder, Secret: "path", In: []string{"path", "query"},
			}, {
				Placeholder: authPlaceholder, Secret: "auth", In: []string{"header"},
			}, {
				Placeholder: apiPlaceholder, Secret: "api", In: []string{"header"},
				Header: &policy.ProxyCredentialHeader{Name: "X-Api-Key", Value: "{placeholder}"},
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyClient(t, server)
	t.Cleanup(client.CloseIdleConnections)
	req := newScanRequest(
		t, upstream.URL+incomingPath+"?token="+originalQuery, strings.NewReader(payload),
	)
	req.Header.Set("Authorization", "Bearer "+authPlaceholder)
	req.Header.Set("X-API-Key", apiPlaceholder)
	req.Header.Set("X-Client-Tag", "fixture-tag")
	req.Header.Set("Connection", "x-client-connection")
	req.Header.Set("X-Client-Connection", "fixture-local")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("upstream response = %s, want 204", resp.Status)
	}
	entry := log.take()
	for _, value := range []string{pathSecret, placeholder, secret, payload, query, cookie, authPlaceholder, authSecret, apiPlaceholder, apiKey} {
		if strings.Contains(entry, value) {
			t.Error("egress log includes a request secret")
		}
	}
	oversize := newScanRequest(t, upstream.URL, strings.NewReader(payload+"x"))
	assertScanBlock(t, client, oversize, blockOversize)
	if got := reviews.Load(); got != 1 {
		t.Errorf("review calls = %d, want 1", got)
	}
}

func TestEgressDefaultConnectOnlyTunnelsExactDestination(t *testing.T) {
	server, err := startTestProxy(t.Context(), t, Config{
		Egress: policy.Egress{
			Deny: []policy.DenyRule{{Name: "deny-ip", MatchHosts: []string{"192.0.2.1"}}},
			Tunnel: []policy.TunnelRule{
				{Name: "raw", Host: "example.test", Port: 8443, Reason: "test tunnel"},
				{Name: "denied-raw", Host: "192.0.2.1", Port: 443, Reason: "test precedence"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		authority string
		want      *goproxy.ConnectAction
	}{
		{"example.test:8443", goproxy.OkConnect},
		{"sub.example.test:8443", server.mitmAction},
		{"example.test:443", server.mitmAction},
		{"192.0.2.1:8443", server.mitmAction},
		{"192.0.2.1:443", goproxy.RejectConnect},
	} {
		t.Run(tt.authority, func(t *testing.T) {
			ctx := &goproxy.ProxyCtx{Req: &http.Request{Method: http.MethodConnect}}
			got, _ := server.handleConnect(tt.authority, ctx)
			if got != tt.want {
				t.Fatalf("CONNECT action = %+v, want %+v", got, tt.want)
			}
			if tt.want == goproxy.RejectConnect &&
				(ctx.Resp == nil || ctx.Resp.StatusCode != http.StatusForbidden) {
				t.Fatalf("CONNECT refusal = %v, want 403 before TLS", ctx.Resp)
			}
		})
	}
}

func TestEgressDeniesHTTPAndConnectBeforeForwarding(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(upstream.Close)
	authority := upstream.Listener.Addr().String()
	host, port := targetHostPort(t, upstream.Listener.Addr())
	server, err := startTestProxy(t.Context(), t, Config{
		Rules: []Rule{{Name: "mutation", MatchHosts: []string{host}}},
		Egress: policy.Egress{
			Deny: []policy.DenyRule{
				{Name: "blocked", MatchHosts: []string{host}, Ports: []uint16{port}},
			},
			Tunnel: []policy.TunnelRule{
				{Name: "raw", Host: host, Port: port, Reason: "test tunnel"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	const trace = "0123456789abcdef0123456789abcdef"
	httpProxy := &url.URL{
		Scheme: "http", Host: server.Addr(), User: url.UserPassword(proxytrace.Username, trace),
	}
	transport := &http.Transport{Proxy: http.ProxyURL(httpProxy)}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	httpResp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	assertEgressRefusal(t, httpResp, authority)

	_, _, connectResp := connectThroughProxy(t, server, authority, trace)
	assertEgressRefusal(t, connectResp, authority)
	if requests.Load() != 0 {
		t.Fatal("denied traffic reached the upstream server")
	}
	if got := server.TakeRefusals("abcdef0123456789abcdef0123456789", false); len(got) != 0 {
		t.Fatalf("another command received refusals: %v", got)
	}
	if got := server.TakeRefusals(trace, false); len(got) != 1 ||
		got[0].GetDestination() != authority ||
		got[0].GetRule() != "blocked" ||
		got[0].GetCode() != proxytrace.DestinationDenied {
		t.Fatalf("unexpected command refusals: %v", got)
	}
}

func TestEgressWildcardAndPorts(t *testing.T) {
	egress, err := (policy.Egress{
		Deny: []policy.DenyRule{{Name: "one-label", MatchHosts: []string{"*.Example.com."}}},
	}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	server := Server{egress: egress}
	for target, want := range map[string]string{
		"API.example.com.":       "one-label",
		"api.example.com:80":     "one-label",
		"api.example.com:443":    "one-label",
		"api.example.com:8080":   "",
		"a.b.example.com:443":    "",
		"example.com:443":        "",
		"api.example.com.au:443": "",
	} {
		dst, err := parseDestination(target, 443)
		if err != nil || server.denyRule(dst) != want {
			t.Errorf("deny rule for %s = %q, want %q (%v)", target, server.denyRule(dst), want, err)
		}
	}
}

func TestEgressExplicitTunnelPassesRawTraffic(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
	host, port := targetHostPort(t, listener.Addr())
	server, err := startTestProxy(t.Context(), t, Config{
		Rules: []Rule{{Name: "mutation", MatchHosts: []string{host}}},
		Egress: policy.Egress{
			MarkersFile: scanMarkerFile(t),
			Tunnel: []policy.TunnelRule{
				{Name: "raw", Host: host, Port: port, Reason: "test echo protocol"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	conn, reader, resp := connectThroughProxy(t, server, listener.Addr().String(), "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %s", resp.Status)
	}
	if _, err := io.WriteString(conn, "raw\n"); err != nil {
		t.Fatal(err)
	}
	if echoed, err := reader.ReadString('\n'); err != nil || echoed != "raw\n" {
		t.Fatalf("echo = %q, error = %v", echoed, err)
	}
}

func TestEgressProxyMarkerIsReserved(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("proxy credentials reached upstream")
		}
		w.Header().Set(refusalHeader, proxytrace.DestinationDenied)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(upstream.Close)
	server, err := startTestProxy(t.Context(), t, Config{})
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{
		Scheme: "http", Host: server.Addr(), User: url.UserPassword(proxytrace.Username, strings.Repeat("a", 32)),
	})}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(refusalHeader) != "" {
		t.Fatalf("upstream response = %s, headers = %v", resp.Status, resp.Header)
	}
}

func targetHostPort(t *testing.T, addr net.Addr) (string, uint16) {
	t.Helper()
	host, rawPort, err := net.SplitHostPort(addr.String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	return host, uint16(port)
}

func connectThroughProxy(
	t *testing.T,
	server *Server,
	authority, trace string,
) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(
		t.Context(),
		"tcp",
		server.Addr(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var auth string
	if trace != "" {
		encoded := base64.StdEncoding.EncodeToString([]byte(proxytrace.Username + ":" + trace))
		auth = "Proxy-Authorization: Basic " + encoded + "\r\n"
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", authority, authority, auth); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return conn, reader, resp
}

func assertEgressRefusal(t *testing.T, resp *http.Response, authority string) {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden ||
		resp.Header.Get(refusalHeader) != proxytrace.DestinationDenied ||
		!strings.Contains(string(body), authority) ||
		!strings.Contains(string(body), `"blocked"`) {
		t.Fatalf("refusal = %s, headers = %v, body = %q", resp.Status, resp.Header, body)
	}
}
