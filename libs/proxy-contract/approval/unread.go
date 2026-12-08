package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// UnreadEndpoint streams the number of unviewed pending requests.
const UnreadEndpoint = "/v1/egress/unread"

// WatchUnread delivers the initial unread count and subsequent changes.
func (c *Client) WatchUnread(ctx context.Context, emit func(int) bool) error {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		"http://q15-proxy"+UnreadEndpoint,
		nil,
	)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("egress unread stream returned HTTP %d", resp.StatusCode)
	}
	decoder := json.NewDecoder(resp.Body)
	for {
		var unread int
		if err := decoder.Decode(&unread); err != nil {
			return err
		}
		if !emit(unread) {
			return nil
		}
	}
}
