package proxy

import (
	"net/http"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// goproxy owns the hijacked CONNECT socket. Its request context is canceled
// only after the handler returns, even if the client has already disconnected.
// A waiting HTTP/1 client must not pipeline data during approval. Poll without
// consuming TLS bytes and conservatively abandon a readable or closed tunnel.
func (s *egressRequest) connected(req *http.Request) bool {
	if req.Context().Err() != nil {
		return false
	}
	if !s.tunneled {
		return true
	}
	socket, ok := s.clientConn.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return false
	}
	waiting := false
	err = raw.Control(func(fd uintptr) {
		events := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(events, 0)
		waiting = err == nil && n == 0
	})
	return err == nil && waiting
}

func (s *Server) awaitApproval(
	req *http.Request,
	state *egressRequest,
	pending *pendingRequest,
) bool {
	if !state.tunneled && state.clientConn != nil {
		// The normal server write deadline is shorter than the approval window.
		_ = state.clientConn.SetWriteDeadline(pending.entry.ExpiresAt.Add(s.server.WriteTimeout))
		defer func() { _ = state.clientConn.SetWriteDeadline(time.Now().Add(s.server.WriteTimeout)) }()
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case approved := <-pending.decision:
			if approved && (!state.connected(req) || !time.Now().Before(pending.entry.ExpiresAt)) {
				pending.finish("expired", 0)
				return false
			}
			return approved
		case <-req.Context().Done():
			pending.expire()
			if <-pending.decision {
				pending.finish("expired", 0)
			}
			return false
		case <-ticker.C:
			if !state.connected(req) {
				pending.expire()
			}
		}
	}
}
