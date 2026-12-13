package proxy

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

const (
	approvalLifetime    = 90 * time.Second
	maxPendingApprovals = 64
	maxPendingBytes     = 64 << 20
	maxApprovalHeaders  = 8 << 10
)

type pendingRequest struct {
	trace    string
	notify   func()
	target   destination
	entry    approval.EgressEntry
	preview  approval.EgressDetails
	queue    *pendingApprovals
	proposal *boundFlow
	rules    *tokenRules
	decision chan bool
	response chan approval.EgressResult
	size     int
	timer    *time.Timer
	seen     bool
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
	trace string,
	target destination,
	input ReviewInput,
	body []byte,
	risks []string,
	proposal *boundFlow,
) *pendingRequest {
	size := len(req.Host) + len(req.URL.String())
	if size > maxApprovalHeaders {
		return nil
	}
	for key, values := range req.Header {
		for _, value := range values {
			size += len(key) + len(value) + 2
			if size > maxApprovalHeaders || !utf8.ValidString(value) {
				return nil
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
		return nil
	}
	// The queue holds at most 64 items. Derive usage under the lock so
	// expiry, cancellation and approval cannot drift from a separate counter.
	available := maxPendingBytes
	for _, pending := range queue.requests {
		available -= pending.size
	}
	if size > available {
		return nil
	}
	if queue.requests == nil {
		queue.requests = make(map[string]*pendingRequest)
	}
	id := rand.Text()
	entry := approval.EgressEntry{
		ID: id, Method: req.Method, Destination: target.String(), Risks: append([]string{}, risks...),
		ExpiresAt: time.Now().Add(approvalLifetime).UTC(),
	}
	endpoint := url.URL{
		Scheme:   req.URL.Scheme,
		Host:     target.String(),
		Path:     input.Path,
		RawQuery: input.Query.Encode(),
	}
	headers := input.previewHeaders()
	slices.Sort(headers)
	pending := &pendingRequest{
		trace:    trace,
		target:   target,
		entry:    entry,
		size:     size,
		queue:    queue,
		decision: make(chan bool, 1),
		response: make(chan approval.EgressResult, 1),
		preview: approval.EgressDetails{
			Entry:            entry,
			URL:              endpoint.String(),
			Headers:          headers,
			Body:             input.BodyText,
			BodyBytes:        len(body),
			Images:           slices.Clone(input.Images),
			Partial:          len(input.Partial) > 0 || input.localCredential,
			LocationMetadata: input.LocationMetadata,
		},
	}
	if proposal != nil {
		pending.proposal, pending.rules = proposal, s.tokenRules
		preview := savedRule{
			boundFlow: *proposal,
			ID:        id,
			CreatedAt: time.Now().UTC(),
		}.preview(
			true,
		)
		pending.preview.Rule = &preview
	}
	pending.timer = time.AfterFunc(approvalLifetime, pending.expire)
	queue.requests[id] = pending
	pending.notify = s.trackApproval(trace, entry)
	pending.notify()
	queue.signalUnreadChange()
	return pending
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

func (queue *pendingApprovals) find(id, action string) (*pendingRequest, string) {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	pending := queue.requests[id]
	if pending == nil || !time.Now().Before(pending.entry.ExpiresAt) {
		return nil, "expired"
	}
	switch action {
	case "remember", "remember_pattern":
		if pending.proposal == nil {
			return nil, "invalid"
		}
		if pending.rules.remember(*pending.proposal, action == "remember_pattern") != nil {
			return nil, "rule_error"
		}
		pending.resolve("sending")
	case "approve":
		pending.resolve("sending")
	case "deny":
		pending.resolve("denied")
	}
	return pending, ""
}

// resolve is called under the queue lock. Only the original handler can
// send the request, and only the first resolution can wake that handler.
func (pending *pendingRequest) resolve(status string) {
	q := pending.queue
	delete(q.requests, pending.entry.ID)
	pending.timer.Stop()
	q.signalUnreadChange()
	q.recordOutcome(approval.Outcome{ID: pending.entry.ID, Status: status})
	if status == "expired" && pending.proposal != nil {
		pending.rules.missedApproval(*pending.proposal)
	}
	if status != "sending" {
		pending.notify()
	}
	pending.decision <- status == "sending"
}

// Command exit can precede detection of a closed CONNECT socket. Only
// unresolved requests belong to the queue. An approved send keeps its receipt.
func (queue *pendingApprovals) expireCommand(trace string) {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	for _, pending := range queue.requests {
		if pending.trace == trace {
			pending.resolve("expired")
		}
	}
}

func (pending *pendingRequest) expire() {
	q := pending.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.requests[pending.entry.ID] == pending {
		pending.resolve("expired")
	}
}

func (pending *pendingRequest) finish(status string, code int) {
	if pending == nil {
		return
	}
	q := pending.queue
	q.mu.Lock()
	if !q.closed {
		q.recordOutcome(
			approval.Outcome{ID: pending.entry.ID, Status: status, UpstreamStatus: code},
		)
	}
	q.mu.Unlock()
	pending.notify()
	pending.response <- approval.EgressResult{Status: status, UpstreamStatus: code}
}

func (queue *pendingApprovals) close() {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	for _, pending := range queue.requests {
		pending.resolve("expired")
	}
	queue.closed = true
	queue.signalUnreadChange()
	clear(queue.requests)
	queue.outcomes = nil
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
	if ctx.Err() != nil {
		return approval.EgressResult{Status: "unavailable"}
	}
	switch request.Action {
	case "rules", "revoke_rule", "save_rule", "save_pattern", "dismiss_rule":
		return s.tokenRules.manage(request)
	case "inspect", "approve", "remember", "remember_pattern", "deny":
	default:
		return approval.EgressResult{Status: "invalid"}
	}
	pending, problem := s.approvals.find(request.ID, request.Action)
	if pending == nil {
		return approval.EgressResult{Status: problem}
	}
	switch request.Action {
	case "inspect":
		return approval.EgressResult{Status: "details", Details: &pending.preview}
	case "deny":
		logAccess(
			ctx,
			pending.entry.Method,
			pending.target,
			"user_denied",
			"",
			slog.String("approval_id", request.ID),
		)
		return approval.EgressResult{Status: "denied"}
	default:
		select {
		case result := <-pending.response:
			return result
		case <-ctx.Done():
			return approval.EgressResult{Status: "delivery_unknown"}
		}
	}
}
