// Package approval defines the private agent-to-proxy approval API.
package approval

import "time"

// SocketPath is mounted only by the agent and proxy.
const SocketPath = "/run/q15-egress/approval.sock"

// Endpoint accepts approval commands over the private socket.
const Endpoint = "/v1/egress"

// EgressRequest addresses a pending request by its proxy-issued ID.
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

// TokenEndpoint describes a single HTTPS operation. An empty field on the
// destination denotes an Authorization bearer token.
type TokenEndpoint struct {
	Host   string `json:"host"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Field  string `json:"field,omitempty"`
	Part   string `json:"part,omitempty"`
}

// TokenFlow is the public, credential-free scope of an approval.
type TokenFlow struct {
	Source         TokenEndpoint `json:"source"`
	Destination    TokenEndpoint `json:"destination"`
	WithCredential bool          `json:"with_credential"`
}

// TokenRule describes either a saved permission or a proxy-generated proposal.
type TokenRule struct {
	ID        string     `json:"id"`
	Flow      TokenFlow  `json:"flow"`
	Pattern   *TokenFlow `json:"pattern,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// EgressDetails presents a redacted preview before credentials are injected.
type EgressDetails struct {
	Rule             *TokenRule  `json:"rule,omitempty"`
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
	Rules          []TokenRule    `json:"rules,omitempty"`
	Suggestions    []TokenRule    `json:"suggestions,omitempty"`
	Pending        []EgressEntry  `json:"pending,omitempty"`
	Details        *EgressDetails `json:"details,omitempty"`
	UpstreamStatus int            `json:"upstream_status,omitempty"`
}
