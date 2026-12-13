package proxy

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/q15co/q15/libs/decision"
	"github.com/q15co/q15/libs/decision/systemone"
)

const ollamaReviewTimeout = 10 * time.Second

type systemOneReviewer struct {
	model  string
	client decision.Client
}

// NewOllamaReviewer uses a direct, bounded connection to Ollama Cloud.
func NewOllamaReviewer(model, apiKey string) (Reviewer, error) {
	if strings.TrimSpace(model) == "" || strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("egress review requires an Ollama model and API key")
	}
	client, err := newOllamaDecisionClient(apiKey)
	if err != nil {
		return nil, err
	}
	return &systemOneReviewer{model: model, client: client}, nil
}

func newOllamaDecisionClient(apiKey string) (*systemone.Client, error) {
	return systemone.NewClient("https://ollama.com/v1", apiKey, "", &http.Client{
		Transport: &http.Transport{
			DialContext:       dialUpstream,
			ForceAttemptHTTP2: true,
			IdleConnTimeout:   90 * time.Second,
		},
		Timeout: ollamaReviewTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	})
}

// These cutoffs were fitted on the revised Clef development set.
var riskThresholds = map[string]float64{
	disclosureRisk: 0.4781,
	credentialRisk: 0.5703,
	hateRisk:       0.2286,
	reputationRisk: 0.3159,
}

func credentialHold() ReviewResult {
	return ReviewResult{Recommendation: ReviewHold, Risks: []string{credentialRisk}}
}

func (r *systemOneReviewer) Review(ctx context.Context, input ReviewInput) (ReviewResult, error) {
	// The opt-in evaluation also invokes this client directly.
	guard := credentialGuard{}
	if input.localCredential || guard.metadata(input) || guard.sensitive([]byte(input.BodyText)) {
		return credentialHold(), nil
	}
	resp, err := r.client.Check(ctx, decision.Request{
		Model: r.model, State: input, Images: input.Images, Questions: reviewQuestions(input),
	})
	if err != nil {
		return ReviewResult{}, err
	}
	result := ReviewResult{
		Recommendation: ReviewAllow,
		InputTokens:    resp.Usage.InputTokens,
		OutputTokens:   resp.Usage.OutputTokens,
	}
	for _, risk := range reviewRisks {
		answer := resp.Answers[risk].Noul
		if answer == nil || !(*answer >= 0 && *answer <= 1) {
			return ReviewResult{}, fmt.Errorf("invalid egress review answer for %s", risk)
		}
		if *answer >= riskThresholds[risk] {
			result.Risks = append(result.Risks, risk)
			result.Recommendation = ReviewHold
		}
	}
	return result, nil
}
