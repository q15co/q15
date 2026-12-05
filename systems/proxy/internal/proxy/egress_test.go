package proxy

import (
	"bufio"
	"encoding/base64"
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

	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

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
	if got := server.TakeRefusals("abcdef0123456789abcdef0123456789"); len(got) != 0 {
		t.Fatalf("another command received refusals: %v", got)
	}
	if got := server.TakeRefusals(trace); len(got) != 1 || got[0].GetDestination() != authority ||
		got[0].GetRule() != "blocked" || got[0].GetCode() != proxytrace.DestinationDenied {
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
