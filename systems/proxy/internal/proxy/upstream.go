package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

var upstreamDialer = net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

var sharedAddressRange = netip.MustParsePrefix("100.64.0.0/10")

func dialUpstream(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := upstreamDialer.DialContext(ctx, network, address)
	if err != nil {
		slog.Warn("proxy upstream dial failed", "destination", address)
		return nil, err
	}
	if remote, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		ip := remote.AddrPort().Addr().Unmap()
		slog.Info(
			"proxy upstream connected",
			"destination",
			address,
			"address_scope",
			addressScope(ip),
		)
	}
	return conn, nil
}

func addressScope(ip netip.Addr) string {
	switch {
	case ip.IsLoopback():
		return "loopback"
	case ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast():
		return "link_local"
	case ip.IsPrivate() || sharedAddressRange.Contains(ip):
		return "private"
	case ip.IsGlobalUnicast():
		return "public"
	default:
		return "other"
	}
}

func tunnelDialer(
	target destination,
	rule string,
) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dialUpstream(ctx, network, address)
		if err != nil {
			return nil, err
		}
		tcp, ok := conn.(*net.TCPConn)
		if !ok {
			_ = conn.Close()
			return nil, fmt.Errorf("tunnel requires a TCP connection")
		}
		return &loggedTunnel{
			tunnelConn: tcp,
			target:     target,
			rule:       rule,
			startedAt:  time.Now(),
		}, nil
	}
}

type tunnelConn interface {
	net.Conn
	CloseRead() error
	CloseWrite() error
}

type loggedTunnel struct {
	tunnelConn
	target      destination
	rule        string
	startedAt   time.Time
	toUpstream  atomic.Int64
	toClient    atomic.Int64
	closeLogged sync.Once
}

func (t *loggedTunnel) Read(buf []byte) (int, error) {
	n, err := t.tunnelConn.Read(buf)
	t.toClient.Add(int64(n))
	return n, err
}

func (t *loggedTunnel) Write(buf []byte) (int, error) {
	n, err := t.tunnelConn.Write(buf)
	t.toUpstream.Add(int64(n))
	return n, err
}

func (t *loggedTunnel) Close() error {
	err := t.tunnelConn.Close()
	t.closeLogged.Do(func() {
		slog.Info(
			"proxy tunnel closed",
			"host",
			t.target.host,
			"port",
			t.target.port,
			"rule",
			t.rule,
			"bytes_to_upstream",
			t.toUpstream.Load(),
			"bytes_to_client",
			t.toClient.Load(),
			"duration_ms",
			time.Since(t.startedAt).Milliseconds(),
		)
	})
	return err
}
