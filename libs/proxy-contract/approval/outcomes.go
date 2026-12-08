package approval

// OutcomesEndpoint reads delivery receipts without changing any hold.
const OutcomesEndpoint = "/v1/egress/outcomes"

// MaxOutcomeIDs bounds an exec session's batch receipt lookup.
const MaxOutcomeIDs = 256

// Outcome is the proxy's delivery receipt for one held request.
type Outcome struct {
	ID             string `json:"id"`
	Status         string `json:"status"`
	UpstreamStatus int    `json:"upstream_status,omitempty"`
}
