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

	"github.com/q15co/q15/libs/proxy-contract/approval"
	"github.com/q15co/q15/libs/proxy-contract/policy"
	"github.com/q15co/q15/libs/proxy-contract/proxytrace"
)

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
		w.Header().Set("Location", "/redirect")
		w.WriteHeader(http.StatusTemporaryRedirect)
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
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		refusals := srv.TakeRefusals(trace)
		if resp.StatusCode != http.StatusForbidden || len(refusals) != 1 ||
			refusals[0].GetApprovalId() == "" {
			t.Fatalf("hold = %d, refusals = %v", resp.StatusCode, refusals)
		}
		return refusals[0].GetApprovalId()
	}
	id := hold()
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
				if result.UpstreamStatus != http.StatusTemporaryRedirect {
					t.Errorf("approval followed a redirect: %v", result)
				}
			case "expired":
			default:
				t.Errorf("unexpected approval result: %v", result)
			}
		})
	}
	approvals.Wait()
	if sends.Load() != 1 || forwarded.Load() != 1 || reviews.Load() != 1 {
		t.Fatalf(
			"sends = %d, upstream calls = %d, reviewer calls = %d",
			sends.Load(),
			forwarded.Load(),
			reviews.Load(),
		)
	}
	want := []approval.Outcome{
		{ID: id, Status: "sent", UpstreamStatus: http.StatusTemporaryRedirect},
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
	hold := func() string {
		return s.saveHeldRequest(
			req,
			destination{host: "example.test", port: 443},
			input,
			data,
			nil,
		)
	}
	first := hold()
	if first == "" {
		t.Fatal("missing hold")
	}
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
	if hold() != "" {
		t.Error("queue exceeded byte budget")
	}
	s.EgressApproval(t.Context(), approval.EgressRequest{Action: "deny", ID: first})
	if hold() == "" {
		t.Error("queue capacity not restored after denial")
	}
}
