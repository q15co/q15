package bridge

import (
	"context"
	"errors"
	"os"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

func egressHandler(client *approval.Client) func(context.Context, string, string) any {
	return func(ctx context.Context, action, id string) any {
		result, err := client.Review(ctx, approval.EgressRequest{Action: action, ID: id})
		switch {
		case errors.Is(err, os.ErrNotExist):
			return approval.EgressResult{Status: "disabled"}
		case err != nil:
			return approval.EgressResult{Status: "unavailable"}
		default:
			return result
		}
	}
}
