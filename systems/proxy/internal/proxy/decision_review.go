package proxy

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

func (s *Server) reviewRequest(
	req *http.Request,
	input ReviewInput,
	body []byte,
) (ReviewResult, string) {
	switch {
	case input.markerMatch:
		return ReviewResult{Recommendation: ReviewHold}, "decision_preflight_block"
	case len(input.Omissions) > 0, len(req.Trailer) > 0, requestsProtocolUpgrade(req.Header):
		return ReviewResult{Recommendation: ReviewUncertain}, "decision_incomplete"
	case s.reviewPreflightBlocked(req, body, input.BodyText):
		return ReviewResult{Recommendation: ReviewHold}, "decision_preflight_block"
	case input.localCredential:
		return credentialHold(), "decision_hold"
	}
	result, err := s.reviewer.Review(req.Context(), input)
	switch {
	case errors.Is(err, errReviewCapacity):
		return ReviewResult{Recommendation: ReviewUncertain}, "decision_overloaded"
	case errors.Is(err, context.DeadlineExceeded):
		return ReviewResult{Recommendation: ReviewUncertain}, "decision_timeout"
	case err != nil:
		return ReviewResult{Recommendation: ReviewUncertain}, "decision_unavailable"
	}
	switch result.Recommendation {
	case ReviewAllow:
		return result, ""
	case ReviewHold:
		return result, "decision_hold"
	case ReviewUncertain:
		return result, "decision_uncertain"
	default:
		return ReviewResult{Recommendation: ReviewUncertain}, "decision_unavailable"
	}
}

func (s *Server) reviewPreflightBlocked(
	req *http.Request,
	body []byte,
	normalizedBody string,
) bool {
	if len(s.bodyScanner.markers) == 0 {
		return false
	}
	if s.bodyScanner.scan(req, body).reason != "" {
		return true
	}
	// Whole-body normalization can expose text that was not visible to the
	// marker scan of the wire representation.
	preview := scanResult{scanner: s.bodyScanner}
	return preview.match([]byte(normalizedBody), "body")
}

func (s *Server) checkReview(
	req *http.Request,
	state *egressRequest,
	target destination,
	input ReviewInput,
	body []byte,
) *http.Response {
	started := time.Now()
	result, reason := s.reviewRequest(req, input, body)
	var proposal *boundFlow
	if x := state.tokens; x != nil && x.flow != nil &&
		(reason == "" || reason == "decision_hold") &&
		!s.tokenRules.permits(*x.flow) {
		proposal = x.flow
		reason = "decision_hold"
		result.Risks = append(result.Risks, "new_credential_use")
	}
	mode := s.egress.Decision.Mode
	attrs := []slog.Attr{
		slog.String("mode", mode),
		slog.String("model", s.egress.Decision.Model),
		slog.String("host", target.host),
		slog.Int("port", int(target.port)),
		slog.String("recommendation", string(result.Recommendation)),
		slog.String("reason", reason),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()),
		slog.Int("input_tokens", result.InputTokens),
		slog.Int("output_tokens", result.OutputTokens),
		slog.Any("risks", result.Risks),
	}
	if input.BodyBytes > 0 {
		attrs = append(
			attrs,
			slog.Int("body_bytes", input.BodyBytes),
			slog.Int("review_images", len(input.Images)),
		)
	}
	if len(input.Partial) > 0 {
		attrs = append(attrs, slog.Any("partial_review", input.Partial))
	}
	if len(input.Omissions) > 0 {
		attrs = append(attrs, slog.Any("input_omissions", input.Omissions))
	}
	slog.LogAttrs(req.Context(), slog.LevelInfo, "proxy egress review", attrs...)
	if mode == policy.DecisionShadow || reason == "" {
		return nil
	}
	if reason == "decision_incomplete" {
		problem := "unsupported_request"
		if len(input.Omissions) > 0 {
			problem = input.Omissions[0]
		}
		return refuseIncompleteReview(req, state, target, problem)
	}
	status := http.StatusForbidden
	message := "q15-proxy held the request for egress review.\n"
	if reason == "decision_hold" && state.trace != "" {
		pending := s.saveHeldRequest(req, state.trace, target, input, body, result.Risks, proposal)
		if pending != nil {
			if s.awaitApproval(req, state, pending) {
				if proposal != nil {
					state.tokens.approved = true
				}
				state.approval = pending
				return nil
			}
			message = "q15-proxy did not send this request. The approval was declined or expired.\n"
		}
	}
	logAccess(req.Context(), req.Method, target, "deny", "", slog.String("reason", reason))
	state.bodyBlocked = true
	if reason == "decision_unavailable" || reason == "decision_timeout" ||
		reason == "decision_overloaded" {
		status = http.StatusServiceUnavailable
		message = "q15-proxy could not obtain an egress review decision.\n"
	}
	resp := proxyResponse(req, status, message)
	if reason == "decision_overloaded" {
		resp.Header.Set("Retry-After", "1")
	}
	resp.Header.Set(egressBlockHeader, reason)
	return resp
}

func refuseIncompleteReview(
	req *http.Request,
	state *egressRequest,
	target destination,
	problem string,
) *http.Response {
	const reason = "decision_incomplete"
	logAccess(req.Context(), decisionMethod(req.Method), target, "deny", "",
		slog.String("reason", reason), slog.String("review_problem", problem))
	state.bodyBlocked = true
	resp := proxyResponse(req, http.StatusForbidden,
		"q15-proxy cannot review this request: "+problem+".\n")
	resp.Header.Set(egressBlockHeader, reason)
	return resp
}
