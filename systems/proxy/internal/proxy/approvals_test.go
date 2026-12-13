package proxy

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxypb"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
	"golang.org/x/sys/unix"
)

func TestInterruptedApprovalPoll(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n       int
		err     error
		waiting bool
	}{
		{"idle", 0, nil, true},
		{"readable or closed", 1, nil, false},
		{"socket error", -1, unix.EBADF, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got := tunnelWaiting(42, func(fds []unix.PollFd, timeout int) (int, error) {
				calls++
				if len(fds) != 1 || fds[0].Fd != 42 || fds[0].Events != unix.POLLIN ||
					timeout != 0 {
					t.Fatal("expected a nonblocking check of the original socket")
				}
				if calls < 3 {
					return -1, unix.EINTR
				}
				return tc.n, tc.err
			})
			if calls != 3 || got != tc.waiting {
				t.Fatalf("waiting = %t after %d polls", got, calls)
			}
		})
	}
}

func TestHeldRequestApprovalSendsOriginalOnce(t *testing.T) {
	const trace = "aabbccddaabbccddaabbccddaabbccdd"
	const payload = `{"note":"synthetic confidential details"}`
	var forwarded, reviews atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != payload || r.Method != "POST" ||
			r.URL.RequestURI() != "/notes?visibility=public" ||
			r.Header.Get("Authorization") != "Bearer injected" ||
			r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf(
				"unexpected approved request: %s %s %q %v",
				r.Method,
				r.URL.RequestURI(),
				body,
				err,
			)
		}
		w.Header().Set("X-Upload", "created")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "version-123")
	}))
	t.Cleanup(upstream.Close)
	srv, err := startTestProxy(t.Context(), t, Config{
		Egress: policy.Egress{
			Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
		},
		Rules: []Rule{
			{
				Name:       "inject",
				MatchHosts: []string{"127.0.0.1"},
				SetHeader:  map[string]string{"Authorization": "Bearer injected"},
			},
		},
		Reviewer: reviewerFunc(func(_ context.Context, input ReviewInput) (ReviewResult, error) {
			reviews.Add(1)
			if input.BodyText != payload {
				t.Errorf("review payload = %q", input.BodyText)
			}
			return ReviewResult{Recommendation: ReviewHold, Risks: []string{disclosureRisk}}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyClient(t, srv)
	t.Cleanup(client.CloseIdleConnections)
	type response struct {
		code    int
		version string
	}
	done := make(chan response, 1)
	hold := func() string {
		t.Helper()
		req := newScanRequest(
			t,
			upstream.URL+"/notes?visibility=public",
			strings.NewReader(payload),
		)
		req.Header.Set(
			"Proxy-Authorization",
			"Basic "+base64.StdEncoding.EncodeToString([]byte(proxytrace.Username+":"+trace)),
		)
		go func() {
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("original command: %v", err)
				done <- response{}
				return
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil ||
				resp.StatusCode == http.StatusCreated && resp.Header.Get("X-Upload") != "created" {
				t.Error("original client lost upstream response")
			}
			done <- response{resp.StatusCode, string(data)}
		}()
		return waitForHold(t, srv)
	}

	updates := make(chan *proxypb.Refusal, 2)
	t.Cleanup(srv.OpenTokenSession(trace, updates))
	id := hold()
	checkUpdate := func() {
		t.Helper()
		select {
		case update := <-updates:
			if update.GetApprovalId() != id || update.GetCode() != "decision_hold" {
				t.Fatalf("unexpected approval update %v", update)
			}
		case <-time.After(time.Second):
			t.Fatal("missing approval update")
		}
	}
	checkUpdate()
	pending := srv.EgressApproval(t.Context(), approval.EgressRequest{Action: "list"}).Pending
	if len(pending) != 1 || pending[0].ID != id || forwarded.Load() != 0 {
		t.Fatalf("request was not held: %v", pending)
	}
	details := srv.EgressApproval(
		t.Context(),
		approval.EgressRequest{Action: "inspect", ID: id},
	).Details
	if details == nil || details.Body != payload ||
		strings.Contains(strings.Join(details.Headers, "\n"), "injected") {
		t.Fatal("approval preview lost the body or included injected credentials")
	}
	if got := srv.ApprovalOutcomes([]string{id}); !slices.Equal(
		got,
		[]approval.Outcome{{ID: id, Status: "pending"}},
	) {
		t.Fatalf("pending outcome = %v", got)
	}
	var sends atomic.Int32
	var approvals sync.WaitGroup
	for range 2 {
		approvals.Go(func() {
			result := srv.EgressApproval(
				t.Context(),
				approval.EgressRequest{Action: "approve", ID: id},
			)
			switch result.Status {
			case "sent":
				sends.Add(1)
				if result.UpstreamStatus != http.StatusCreated {
					t.Errorf("approval lost the upstream status: %v", result)
				}
			case "expired":
			default:
				t.Errorf("unexpected approval result: %v", result)
			}
		})
	}
	approvals.Wait()
	if got := <-done; got.code != http.StatusCreated || got.version != "version-123" {
		t.Fatalf("original call = %v", got)
	}
	checkUpdate()
	if got := srv.TakeRefusals(trace, false); len(got) != 1 || got[0].GetApprovalId() != id {
		t.Fatalf("missing receipt reference after successful send: %v", got)
	}
	if sends.Load() != 1 || forwarded.Load() != 1 || reviews.Load() != 1 {
		t.Fatalf(
			"sends = %d, upstream calls = %d, reviewer calls = %d",
			sends.Load(),
			forwarded.Load(),
			reviews.Load(),
		)
	}
	want := []approval.Outcome{
		{ID: id, Status: "sent", UpstreamStatus: http.StatusCreated},
	}
	for range 2 {
		if got := srv.ApprovalOutcomes([]string{id, "unrelated"}); !slices.Equal(got, want) {
			t.Fatalf("completed outcomes = %v, want %v", got, want)
		}
	}
	id = hold()
	if result := srv.EgressApproval(t.Context(), approval.EgressRequest{Action: "deny", ID: id}); result.Status != "denied" {
		t.Fatalf("discard = %v", result)
	}
	if got := <-done; got.code != http.StatusForbidden {
		t.Fatalf("denied call = %v", got)
	}
	if result := srv.EgressApproval(t.Context(), approval.EgressRequest{Action: "approve", ID: id}); result.Status != "expired" ||
		forwarded.Load() != 1 {
		t.Fatalf("discarded request approval = %v", result)
	}
	if got := srv.ApprovalOutcomes([]string{id}); !slices.Equal(
		got,
		[]approval.Outcome{{ID: id, Status: "denied"}},
	) {
		t.Fatalf("discard outcome = %v", got)
	}

}

func TestApprovalPreviewAndQueueBudget(t *testing.T) {
	s := &Server{}
	t.Cleanup(s.approvals.close)
	req := httptest.NewRequest("POST", "https://example.test/asset", nil)
	data := reviewPNG(t, 60, 30)
	input := reviewBody(t, data, "image/png")
	input.Partial = []string{"sampled_text"}
	input.LocationMetadata = true
	hold := func() *pendingRequest {
		return s.saveHeldRequest(
			req, "",
			destination{host: "example.test", port: 443},
			input,
			data,
			nil,
			nil,
		)
	}
	held := hold()
	if held == nil {
		t.Fatal("missing hold")
	}
	first := held.entry.ID
	details := s.EgressApproval(
		t.Context(),
		approval.EgressRequest{Action: "inspect", ID: first},
	).Details
	if details == nil || !details.Partial || !details.LocationMetadata ||
		!slices.Equal(details.Images, input.Images) ||
		len(details.Images) != 1 ||
		details.BodyBytes != len(data) {
		t.Fatal("preview was lost")
	}
	s.approvals.mu.Lock()
	pending := s.approvals.requests[first]
	if pending.size < len(data)+len(input.Images[0])+len(input.BodyText) {
		t.Error("missing retained bytes")
	}
	pending.size = maxPendingBytes - 1
	s.approvals.mu.Unlock()
	if hold() != nil {
		t.Error("queue exceeded byte budget")
	}
	s.EgressApproval(t.Context(), approval.EgressRequest{Action: "deny", ID: first})
	if hold() == nil {
		t.Error("queue capacity not restored after denial")
	}
}

func waitForHold(t *testing.T, s *Server) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		_, changed := s.approvals.unreadSnapshot()
		if entries := s.approvals.list(false); len(entries) != 0 {
			return entries[0].ID
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatal("timed out waiting for hold")
		}
	}
}

func TestAbandonedApprovalCannotSend(t *testing.T) {
	for _, scenario := range []string{"expired", "canceled", "shutdown", "command_exit"} {
		t.Run(scenario, func(t *testing.T) {
			s := &Server{}
			t.Cleanup(s.approvals.close)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, "POST", "https://example.test/", nil)
			pending := s.saveHeldRequest(
				req, sessionTrace,
				destination{host: "example.test", port: 443},
				ReviewInput{},
				nil,
				nil,
				nil,
			)
			done := make(chan bool, 1)
			go func() { done <- s.awaitApproval(req, &egressRequest{}, pending) }()
			switch scenario {
			case "expired":
				pending.expire()
			case "canceled":
				cancel()
			case "command_exit":
				s.TakeRefusals("abcdef0123456789abcdef0123456789", true)
				if got := s.ApprovalOutcomes([]string{pending.entry.ID}); len(got) != 1 ||
					got[0].Status != "pending" {
					t.Fatalf("unrelated command affected hold: %v", got)
				}
				s.TakeRefusals(sessionTrace, true)
				if got := s.ApprovalOutcomes([]string{pending.entry.ID}); len(got) != 1 ||
					got[0].Status != "expired" {
					t.Fatalf("terminal snapshot raced pending receipt: %v", got)
				}
			case "shutdown":
				s.approvals.close()
			}
			select {
			case approved := <-done:
				if approved {
					t.Fatal("abandoned request approved")
				}
			case <-time.After(time.Second):
				t.Fatal("waiting client was not released")
			}
			if got := s.EgressApproval(t.Context(), approval.EgressRequest{Action: "approve", ID: pending.entry.ID}); got.Status != "expired" {
				t.Fatalf("stale approval = %v", got)
			}
		})
	}
}
