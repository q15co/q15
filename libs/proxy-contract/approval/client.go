package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
)

// Client uses the private approval socket shared by the agent and proxy.
type Client struct {
	http *http.Client
}

// NewClient creates a Unix socket client without opening a connection.
func NewClient(path string) *Client {
	return &Client{http: &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Review reads the hold queue or handles an authenticated browser action.
func (c *Client) Review(ctx context.Context, request EgressRequest) (EgressResult, error) {
	var result EgressResult
	err := c.post(ctx, Endpoint, request, &result)
	return result, err
}

// Outcomes reads receipts for the holds reported by an exec session.
func (c *Client) Outcomes(ctx context.Context, ids []string) ([]Outcome, error) {
	var result []Outcome
	err := c.post(ctx, OutcomesEndpoint, ids, &result)
	return result, err
}

func (c *Client) post(ctx context.Context, path string, input, result any) error {
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"http://q15-proxy"+path,
		bytes.NewReader(encoded),
	)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("egress approval socket returned HTTP %d", resp.StatusCode)
	}
	// Bounded token rules can include two paths and their proposed patterns.
	limit := int64(2 << 20)
	if request, ok := input.(EgressRequest); ok && request.Action == "inspect" {
		// Four 2 MiB previews in Base64, plus the escaped request metadata and text.
		limit = 12 << 20
	}
	return json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(result)
}
