package exec

import (
	"context"
	"fmt"
	"time"

	"github.com/q15co/q15/libs/exec-contract/execpb"
	"github.com/q15co/q15/libs/proxy-contract/approval"
)

func (r *Read) approvalOutcomes(
	ctx context.Context,
	session *execpb.Session,
) map[string]approval.Outcome {
	var ids []string
	for _, refusal := range session.GetProxyRefusals() {
		if id := refusal.GetApprovalId(); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	byID := make(map[string]approval.Outcome, len(ids))
	outcomes, err := r.getApprovalOutcomes(lookupCtx, ids)
	if err != nil {
		return byID
	}
	for _, outcome := range outcomes {
		byID[outcome.ID] = outcome
	}
	return byID
}

func formatApprovalOutcome(
	refusal *execpb.ProxyRefusal,
	outcomes map[string]approval.Outcome,
) string {
	id := refusal.GetApprovalId()
	label := fmt.Sprintf(
		"Proxy hold for %s (ID %s). ",
		singleLine(refusal.GetDestination()),
		singleLine(id),
	)
	if outcomes == nil {
		return label + "Use exec_read on this session for the receipt. Do not retry the command."
	}
	if outcomes[id].Status == "pending" {
		return label + "The user can review it under Approvals in q15-web. Approval resumes the original request. Use exec_read on this session. Do not resend it."
	}
	outcome := outcomes[id]
	switch outcome.Status {
	case "sending":
		return label + "Approved. The proxy is waiting for the destination's response."
	case "sent":
		return label + fmt.Sprintf(
			"Approved request sent. The destination returned HTTP %d. Continue the same session and do not resend the request.",
			outcome.UpstreamStatus,
		)
	case "denied":
		return label + "The user discarded the request."
	case "expired":
		return label + "The approval window expired or the client disconnected. The request was not sent. Do not retry without permission."
	case "blocked":
		return label + "The proxy's network policy blocked the approved request."
	case "delivery_unknown":
		return label + "The destination did not confirm delivery. Check the destination before attempting another send."
	default:
		return label + "The approval receipt is unavailable."
	}
}
