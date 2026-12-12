package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/approval"
)

const (
	approvalLifetime    = 10 * time.Minute
	maxPendingApprovals = 64
	maxPendingBytes     = 64 << 20
	maxApprovalHeaders  = 8 << 10
)

type pendingRequest struct {
	target           destination
	entry            approval.EgressEntry
	req              *http.Request
	body             []byte
	text             string
	images           []string
	partial          bool
	locationMetadata bool
	size             int
	timer            *time.Timer
	seen             bool
}

type pendingApprovals struct {
	mu       sync.Mutex
	requests map[string]*pendingRequest
	outcomes []approval.Outcome
	changed  chan struct{}
	closed   bool
}

func (s *Server) saveHeldRequest(
	req *http.Request,
	target destination,
	input ReviewInput,
	body []byte,
	risks []string,
) string {
	size := len(req.Host) + len(req.URL.String())
	if size > maxApprovalHeaders {
		return ""
	}
	for key, values := range req.Header {
		for _, value := range values {
			size += len(key) + len(value) + 2
			if size > maxApprovalHeaders || !utf8.ValidString(value) {
				return ""
			}
		}
	}
	size += len(body) + len(input.BodyText)
	for _, preview := range input.Images {
		size += len(preview)
	}
	queue := &s.approvals
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if queue.closed || len(queue.requests) >= maxPendingApprovals {
		return ""
	}
	// The queue holds at most 64 items. Derive usage under the lock so
	// expiry, cancellation and approval cannot drift from a separate counter.
	available := maxPendingBytes
	for _, pending := range queue.requests {
		available -= pending.size
	}
	if size > available {
		return ""
	}
	if queue.requests == nil {
		queue.requests = make(map[string]*pendingRequest)
	}
	id := rand.Text()
	snapshot := req.Clone(context.Background())
	snapshot.Body = http.NoBody
	snapshot.GetBody = nil
	snapshot.Response = nil
	snapshot.TLS = nil
	entry := &pendingRequest{
		target: target,
		entry: approval.EgressEntry{
			ID: id, Method: req.Method, Destination: target.String(), Risks: append([]string{}, risks...),
			ExpiresAt: time.Now().Add(approvalLifetime).UTC(),
		},
		req: snapshot, body: slices.Clone(body), text: input.BodyText,
		size: size, images: slices.Clone(input.Images), partial: len(input.Partial) > 0,
		locationMetadata: input.LocationMetadata,
	}
	entry.timer = time.AfterFunc(approvalLifetime, func() {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		if queue.requests[id] == entry {
			delete(queue.requests, id)
			queue.signalUnreadChange()
			queue.recordOutcome(approval.Outcome{ID: id, Status: "expired"})
		}
	})
	queue.requests[id] = entry
	queue.signalUnreadChange()
	return id
}

func (queue *pendingApprovals) list(markSeen bool) []approval.EgressEntry {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	now := time.Now()
	var entries []approval.EgressEntry
	for _, pending := range queue.requests {
		if now.Before(pending.entry.ExpiresAt) {
			entries = append(entries, pending.entry)
			if markSeen && !pending.seen {
				pending.seen = true
				queue.signalUnreadChange()
			}
		}
	}
	slices.SortFunc(entries, func(a, b approval.EgressEntry) int {
		return b.ExpiresAt.Compare(a.ExpiresAt)
	})
	return entries
}

func (queue *pendingApprovals) find(id, action string) *pendingRequest {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	pending := queue.requests[id]
	if pending == nil || !time.Now().Before(pending.entry.ExpiresAt) {
		return nil
	}
	switch action {
	case "approve":
		delete(queue.requests, id)
		pending.timer.Stop()
		queue.signalUnreadChange()
		queue.recordOutcome(approval.Outcome{ID: id, Status: "sending"})
	case "deny":
		delete(queue.requests, id)
		pending.timer.Stop()
		queue.signalUnreadChange()
		queue.recordOutcome(approval.Outcome{ID: id, Status: "denied"})
	}
	return pending
}

func (queue *pendingApprovals) close() {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	for _, pending := range queue.requests {
		pending.timer.Stop()
	}
	queue.closed = true
	queue.signalUnreadChange()
	clear(queue.requests)
	queue.outcomes = nil
}

func (pending *pendingRequest) details() *approval.EgressDetails {
	headers := make([]string, 0, len(pending.req.Header)+1)
	for name, values := range pending.req.Header {
		for _, value := range values {
			headers = append(headers, name+": "+value)
		}
	}
	if pending.req.Host != "" {
		headers = append(headers, "Host: "+pending.req.Host)
	}
	slices.Sort(headers)
	return &approval.EgressDetails{
		Entry: pending.entry, URL: pending.req.URL.Redacted(), Headers: headers, Body: pending.text,
		BodyBytes: len(pending.body), Images: slices.Clone(pending.images),
		Partial: pending.partial, LocationMetadata: pending.locationMetadata,
	}
}

// EgressApproval reads or resolves a hold over the private approval socket.
func (s *Server) EgressApproval(
	ctx context.Context,
	request approval.EgressRequest,
) approval.EgressResult {
	if request.Action == "list" || request.Action == "view" {
		return approval.EgressResult{
			Status:  "pending",
			Pending: s.approvals.list(request.Action == "view"),
		}
	}
	if request.Action != "inspect" && request.Action != "approve" && request.Action != "deny" {
		return approval.EgressResult{Status: "invalid"}
	}
	if ctx.Err() != nil {
		return approval.EgressResult{Status: "unavailable"}
	}
	pending := s.approvals.find(request.ID, request.Action)
	if pending == nil {
		return approval.EgressResult{Status: "expired"}
	}
	switch request.Action {
	case "inspect":
		return approval.EgressResult{Status: "details", Details: pending.details()}
	case "deny":
		logAccess(
			ctx,
			pending.req.Method,
			pending.target,
			"user_denied",
			"",
			slog.String("approval_id", request.ID),
		)
		return approval.EgressResult{Status: "denied"}
	default:
		result := s.forwardApproval(ctx, pending)
		s.approvals.mu.Lock()
		s.approvals.recordOutcome(approval.Outcome{
			ID: request.ID, Status: result.Status, UpstreamStatus: result.UpstreamStatus,
		})
		s.approvals.mu.Unlock()
		return result
	}
}

func (s *Server) forwardApproval(
	ctx context.Context,
	pending *pendingRequest,
) approval.EgressResult {
	req := pending.req.Clone(ctx)
	if len(pending.body) != 0 {
		req.Body = io.NopCloser(bytes.NewReader(pending.body))
	}
	target := pending.target
	if s.denyRule(target) != "" {
		return approval.EgressResult{Status: "blocked"}
	}
	if _, blocked := s.prepareUpstream(req, &egressRequest{}, target, pending.body); blocked != nil {
		_ = blocked.Body.Close()
		return approval.EgressResult{Status: "blocked"}
	}
	if requestsProtocolUpgrade(req.Header) {
		return approval.EgressResult{Status: "blocked"}
	}
	for _, value := range req.Header.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			req.Header.Del(strings.TrimSpace(name))
		}
	}
	goproxy.RemoveProxyHeaders(&goproxy.ProxyCtx{Proxy: s.forwardProxy}, req)
	transport := s.forwardProxy.Tr.Clone()
	transport.DisableKeepAlives = true
	defer transport.CloseIdleConnections()
	resp, err := transport.RoundTrip(req)
	if err != nil {
		logAccess(
			ctx,
			req.Method,
			target,
			"approved_delivery_unknown",
			"",
			slog.String("approval_id", pending.entry.ID),
		)
		return approval.EgressResult{Status: "delivery_unknown"}
	}
	_ = resp.Body.Close()
	logAccess(
		ctx,
		req.Method,
		target,
		"user_approved",
		"",
		slog.String("approval_id", pending.entry.ID),
		slog.Int("upstream_status", resp.StatusCode),
	)
	return approval.EgressResult{Status: "sent", UpstreamStatus: resp.StatusCode}
}
