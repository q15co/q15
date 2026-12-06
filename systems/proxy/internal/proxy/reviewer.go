package proxy

import "context"

// Reviewer assesses a request without controlling how the proxy handles its recommendation.
type Reviewer interface {
	Review(context.Context, ReviewInput) (ReviewResult, error)
}

// Recommendation describes what the reviewer recommends for the request.
type Recommendation string

// Review recommendations distinguish approval, a hold, and insufficient evidence.
const (
	ReviewAllow     Recommendation = "allow"
	ReviewHold      Recommendation = "hold"
	ReviewUncertain Recommendation = "uncertain"
)

// ReviewResult contains a recommendation and the usage reported by the provider.
type ReviewResult struct {
	Recommendation Recommendation
	Risks          []string
	InputTokens    int
	OutputTokens   int
}
