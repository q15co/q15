package exec

import (
	"context"
	"fmt"
	"time"

	"github.com/q15co/q15/libs/exec-contract/execpb"
	"github.com/q15co/q15/libs/proxy-contract/approval"
)

type outcomeLookup func(context.Context, []string) ([]approval.Outcome, error)

func (lookup outcomeLookup) forSession(
	ctx context.Context,
	session *execpb.Session,
) map[string]approval.Outcome {
	var ids []string
	for _, refusal := range session.GetProxyRefusals() {
		if id := refusal.GetApprovalId(); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || lookup == nil {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	byID := make(map[string]approval.Outcome, len(ids))
	outcomes, err := lookup(lookupCtx, ids)
	if err != nil {
		return byID
	}
	for _, outcome := range outcomes {
		byID[outcome.ID] = outcome
	}
	return byID
}

func formatApprovalOutcome(destination string, outcome approval.Outcome) string {
	label := fmt.Sprintf("Proxy approval for %s — ", singleLine(destination))
	switch outcome.Status {
	case "pending":
		return label + "pending in q15-web Approvals."
	case "sending":
		return label + "approved, awaiting the destination's response. Do not resend."
	case "sent":
		return label + fmt.Sprintf(
			"approved and sent, HTTP %d. Do not resend.",
			outcome.UpstreamStatus,
		)
	case "denied":
		return label + "discarded by the user. Do not retry."
	case "expired":
		return label + "expired or disconnected before sending. Ask before retrying."
	case "blocked":
		return label + "approved, then blocked by network policy."
	case "delivery_unknown":
		return label + "delivery unconfirmed. Check destination state before any retry."
	default:
		return label + "receipt unavailable. Do not assume delivery or retry."
	}
}
