package proxy

import (
	"slices"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

const maxApprovalOutcomes = 256

// recordOutcome requires the approval queue lock. Final results replace the sending receipt.
func (queue *pendingApprovals) recordOutcome(outcome approval.Outcome) {
	if queue.closed {
		return
	}
	for i, old := range queue.outcomes {
		if old.ID == outcome.ID {
			queue.outcomes = slices.Delete(queue.outcomes, i, i+1)
			break
		}
	}
	if len(queue.outcomes) == maxApprovalOutcomes {
		queue.outcomes = slices.Delete(queue.outcomes, 0, 1)
	}
	queue.outcomes = append(queue.outcomes, outcome)
}

// ApprovalOutcomes reads the status of holds without returning any request or response content.
func (s *Server) ApprovalOutcomes(ids []string) []approval.Outcome {
	queue := &s.approvals
	queue.mu.Lock()
	defer queue.mu.Unlock()
	recent := make(map[string]approval.Outcome, len(queue.outcomes))
	for _, outcome := range queue.outcomes {
		recent[outcome.ID] = outcome
	}
	result := make([]approval.Outcome, 0, len(ids))
	now := time.Now()
	for _, id := range ids {
		if pending := queue.requests[id]; pending != nil {
			status := "pending"
			if !now.Before(pending.entry.ExpiresAt) {
				status = "expired"
			}
			result = append(result, approval.Outcome{ID: id, Status: status})
		} else if outcome, ok := recent[id]; ok {
			result = append(result, outcome)
		}
	}
	return result
}
