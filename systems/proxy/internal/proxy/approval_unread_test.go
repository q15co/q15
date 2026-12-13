package proxy

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

func TestApprovalUnreadTracksUnviewedPendingRequests(t *testing.T) {
	srv := &Server{}
	t.Cleanup(srv.approvals.close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	counts := make(chan int)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.WatchApprovalUnread(ctx, func(count int) bool {
			select {
			case counts <- count:
				return true
			case <-ctx.Done():
				return false
			}
		})
	}()
	expectCount := func(want int) {
		t.Helper()
		select {
		case count := <-counts:
			if count != want {
				t.Fatalf("unread = %d, want %d", count, want)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for unread = %d", want)
		}
	}
	hold := func() string {
		t.Helper()
		req := httptest.NewRequest("POST", "https://example.test/", nil)
		id := srv.saveHeldRequest(
			req, "",
			destination{host: "example.test", port: 443},
			ReviewInput{},
			nil,
			[]string{disclosureRisk},
			nil,
		)
		if id == nil {
			t.Fatal("hold was not saved")
		}
		return id.entry.ID
	}
	expectCount(0)
	first := hold()
	expectCount(1)
	srv.EgressApproval(ctx, approval.EgressRequest{Action: "list"})
	if count, _ := srv.approvals.unreadSnapshot(); count != 1 {
		t.Fatalf("read-only list changed unread = %d", count)
	}
	view := srv.EgressApproval(ctx, approval.EgressRequest{Action: "view"})
	expectCount(0)
	if len(view.Pending) != 1 || view.Pending[0].ID != first {
		t.Fatalf("view removed the pending hold: %v", view.Pending)
	}
	second := hold()
	expectCount(1)
	srv.EgressApproval(ctx, approval.EgressRequest{Action: "deny", ID: second})
	expectCount(0)
	cancel()
	<-done
}
