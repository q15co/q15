package proxy

import (
	"slices"
	"sync"

	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/proxypb"
)

const maxTrackedRefusals = 256

type refusalHistory struct {
	mu      sync.Mutex
	entries []trackedRefusal
}

type trackedRefusal struct {
	trace   string
	refusal *proxypb.Refusal
}

func (h *refusalHistory) record(trace string, refusal *proxypb.Refusal) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, entry := range h.entries {
		if entry.trace == trace && entry.refusal.GetDestination() == refusal.GetDestination() &&
			entry.refusal.GetCode() == refusal.GetCode() && entry.refusal.GetRule() == refusal.GetRule() &&
			entry.refusal.GetApprovalId() == refusal.GetApprovalId() {
			return
		}
	}
	if len(h.entries) == maxTrackedRefusals {
		h.entries = slices.Delete(h.entries, 0, 1)
	}
	h.entries = append(h.entries, trackedRefusal{trace: trace, refusal: refusal})
}

// TakeRefusals drains the recorded refusals for one command trace.
func (s *Server) TakeRefusals(trace string, commandFinished bool) []*proxypb.Refusal {
	if commandFinished {
		s.approvals.expireCommand(trace)
	}
	h := &s.refusals
	h.mu.Lock()
	defer h.mu.Unlock()
	var result []*proxypb.Refusal
	h.entries = slices.DeleteFunc(h.entries, func(entry trackedRefusal) bool {
		if entry.trace != trace {
			return false
		}
		result = append(result, entry.refusal)
		return true
	})
	return result
}

// Keep the ID for the exit snapshot even if the command exits before the
// stream delivers the notification. A slow observer must never hold up HTTP.
func (s *Server) trackApproval(trace string, entry approval.EgressEntry) func() {
	if trace == "" {
		return func() {}
	}
	hold := &proxypb.Refusal{
		Destination: entry.Destination,
		Code:        "decision_hold",
		ApprovalId:  entry.ID,
	}
	s.refusals.record(trace, hold)
	session := s.tokens.session(trace)
	if session == nil {
		return func() {}
	}
	return func() {
		select {
		case session.updates <- hold:
		default:
		}
	}
}
