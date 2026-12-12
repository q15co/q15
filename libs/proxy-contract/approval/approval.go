// Package approval defines the private agent-to-proxy approval API.
package approval

import "time"

// SocketPath is mounted only by the agent and proxy.
const SocketPath = "/run/q15-egress/approval.sock"

// Endpoint accepts approval commands over the private socket.
const Endpoint = "/v1/egress"

// EgressRequest addresses a single saved request by its proxy-issued ID.
type EgressRequest struct {
	Action string `json:"action"`
	ID     string `json:"id,omitempty"`
}

// EgressEntry lists a hold without including its request contents.
type EgressEntry struct {
	ID          string    `json:"id"`
	Method      string    `json:"method"`
	Destination string    `json:"destination"`
	Risks       []string  `json:"risks"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// EgressDetails presents the saved request before credentials are injected.
type EgressDetails struct {
	Entry            EgressEntry `json:"entry"`
	URL              string      `json:"url"`
	Headers          []string    `json:"headers"`
	Body             string      `json:"body"`
	BodyBytes        int         `json:"body_bytes,omitempty"`
	Partial          bool        `json:"partial,omitempty"`
	LocationMetadata bool        `json:"location_metadata,omitempty"`
	Images           []string    `json:"images,omitempty"`
}

// EgressResult carries the outcome of an approval command.
type EgressResult struct {
	Status         string         `json:"status"`
	Pending        []EgressEntry  `json:"pending,omitempty"`
	Details        *EgressDetails `json:"details,omitempty"`
	UpstreamStatus int            `json:"upstream_status,omitempty"`
}
