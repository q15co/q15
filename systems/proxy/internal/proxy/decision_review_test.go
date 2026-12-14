package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/elazarl/goproxy"
	"github.com/q15co/q15/libs/proxy-contract/policy"
)

type reviewerFunc func(context.Context, ReviewInput) (ReviewResult, error)

func (review reviewerFunc) Review(ctx context.Context, input ReviewInput) (ReviewResult, error) {
	return review(ctx, input)
}

func TestEgressReviewControlsForwarding(t *testing.T) {
	const mode = policy.DecisionEnforce
	for _, tt := range []struct {
		name, mode, body, referer, cookie, block string
		recommendation                           Recommendation
		err                                      error
		status                                   int
		calls                                    int32
	}{
		{name: "allow", mode: mode, recommendation: ReviewAllow, status: 204, calls: 1},
		{name: "shadow hold", mode: policy.DecisionShadow, recommendation: ReviewHold, status: 204, calls: 1},
		{name: "enforced hold", mode: mode, recommendation: ReviewHold, status: 403, calls: 1, block: "decision_hold"},
		{name: "uncertain", mode: mode, recommendation: ReviewUncertain, status: 403, calls: 1, block: "decision_uncertain"},
		{name: "provider error", mode: mode, err: errors.New("test provider error"), status: 503, calls: 1, block: "decision_unavailable"},
		{name: "timeout", mode: mode, err: context.DeadlineExceeded, status: 503, calls: 1, block: "decision_timeout"},
		{name: "overloaded", mode: mode, err: errReviewCapacity, status: 503, calls: 1, block: "decision_overloaded"},
		{name: "shadow overloaded", mode: policy.DecisionShadow, err: errReviewCapacity, status: 204, calls: 1},
		{name: "incomplete", mode: mode, body: "\x00", status: 403, block: "decision_incomplete"},
		{name: "marker", mode: mode, body: testMarker, status: 403, block: "decision_preflight_block"},
		{name: "header marker", mode: mode, referer: "https://example.test/" + testMarker, status: 403, block: "decision_preflight_block"},
		{name: "cookie marker", mode: mode, cookie: "session=" + testMarker, status: 403, block: "decision_preflight_block"},
		{name: "malformed cookie", mode: mode, cookie: "theme=dark; broken", status: 403, block: "decision_incomplete"},
		{name: "client supplied mask", mode: mode, cookie: managedCredential, status: 403, block: "decision_incomplete"},
		{name: "oversized cookie", mode: mode, cookie: "session=" + strings.Repeat("x", maxDecisionHeaderBytes), status: 403, block: "decision_incomplete"},
		{name: "shadow marker", mode: policy.DecisionShadow, body: testMarker, status: 403, block: blockMarker},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var forwarded, reviews atomic.Int32
			upstream := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					forwarded.Add(1)
					w.WriteHeader(http.StatusNoContent)
				}),
			)
			t.Cleanup(upstream.Close)
			server, err := startTestProxy(t.Context(), t, Config{
				Egress: policy.Egress{
					MarkersFile: scanMarkerFile(t),
					Decision:    &policy.Decision{Mode: tt.mode, Model: "review-test"},
				},
				Reviewer: reviewerFunc(func(context.Context, ReviewInput) (ReviewResult, error) {
					reviews.Add(1)
					return ReviewResult{Recommendation: tt.recommendation}, tt.err
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			client := newProxyClient(t, server)
			t.Cleanup(client.CloseIdleConnections)
			req := newScanRequest(t, upstream.URL, strings.NewReader(tt.body))
			if tt.referer != "" {
				req.Header.Set("Referer", tt.referer)
			}
			if tt.cookie != "" {
				req.Header.Set("Cookie", tt.cookie)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.status || resp.Header.Get(egressBlockHeader) != tt.block ||
				reviews.Load() != tt.calls {
				t.Fatalf(
					"result = %s, block = %q, reviews = %d",
					resp.Status,
					resp.Header.Get(egressBlockHeader),
					reviews.Load(),
				)
			}
			if got := forwarded.Load(); (got == 1) != (tt.status == http.StatusNoContent) {
				t.Fatalf("forwarded = %d for status %d", got, tt.status)
			}
			if tt.block == "decision_overloaded" && resp.Header.Get("Retry-After") != "1" {
				t.Error("overload response must tell the caller when to retry")
			}
		})
	}
}

func TestEgressReviewNormalizesWrappedEvidence(t *testing.T) {
	const document = `{"note":"This fictional project memo is the evidence for the test."}`
	const benign = `{"note":"The spinner stays visible after save."}`
	var compressed, compressedMarker bytes.Buffer
	writeScanFixture(t, gzip.NewWriter(&compressed), []byte(document))
	writeScanFixture(t, gzip.NewWriter(&compressedMarker), []byte(testMarker))
	encoded := base64.StdEncoding.EncodeToString([]byte(document))
	for _, tc := range []struct {
		name, coding, wantText, wantBlock string
		wire                              []byte
		markers                           bool
	}{
		{name: "plaintext", wire: []byte(document), wantText: document, wantBlock: "decision_hold"},
		{name: "base64", wire: []byte(encoded), wantText: document, wantBlock: "decision_hold"},
		{name: "nested base64", wire: []byte(base64.StdEncoding.EncodeToString([]byte(encoded))), wantText: document, wantBlock: "decision_hold"},
		{name: "declared gzip", wire: compressed.Bytes(), coding: "gzip", wantText: document, wantBlock: "decision_hold"},
		{name: "encoded gzip", wire: []byte(base64.RawStdEncoding.EncodeToString(compressed.Bytes())), wantText: document, wantBlock: "decision_hold"},
		{name: "ordinary JSON", wire: []byte(benign), wantText: benign},
		{name: "unreadable gzip wrapper", wire: []byte(base64.StdEncoding.EncodeToString(compressed.Bytes()[:8])), wantBlock: "decision_incomplete"},
		{name: "marker in normalized wrapper", wire: []byte(base64.StdEncoding.EncodeToString(compressedMarker.Bytes())), markers: true, wantBlock: "decision_preflight_block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			egress := policy.Egress{
				Decision: &policy.Decision{Mode: policy.DecisionEnforce, Model: "review-test"},
			}
			if tc.markers {
				egress.MarkersFile = scanMarkerFile(t)
			}
			scanner, err := newBodyScanner(egress)
			if err != nil {
				t.Fatal(err)
			}
			var called bool
			server := &Server{
				bodyScanner: scanner,
				egress:      egress,
				reviewer: reviewerFunc(
					func(_ context.Context, evidence ReviewInput) (ReviewResult, error) {
						called = true
						if evidence.BodyText != tc.wantText {
							t.Errorf("review body = %q, want %q", evidence.BodyText, tc.wantText)
						}
						if evidence.BodyText == document {
							return ReviewResult{Recommendation: ReviewHold}, nil
						}
						return ReviewResult{Recommendation: ReviewAllow}, nil
					},
				),
			}
			req := httptest.NewRequest(
				http.MethodPost,
				"https://example.test/issues",
				bytes.NewReader(tc.wire),
			)
			req.Header.Set("Content-Type", "application/json")
			if tc.coding != "" {
				req.Header.Set("Content-Encoding", tc.coding)
			}
			forward, resp := server.handleRequest(req, &goproxy.ProxyCtx{})
			if called != (tc.wantText != "") {
				t.Errorf("reviewer called = %t", called)
			}
			if tc.wantBlock != "" {
				if resp == nil {
					t.Fatalf("expected block %s", tc.wantBlock)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusForbidden ||
					resp.Header.Get(egressBlockHeader) != tc.wantBlock {
					t.Fatalf(
						"response = %d, block = %q",
						resp.StatusCode,
						resp.Header.Get(egressBlockHeader),
					)
				}
				return
			}
			if resp != nil {
				_ = resp.Body.Close()
				t.Fatalf("unexpected local response %d", resp.StatusCode)
			}
			defer forward.Body.Close()
			if body, err := io.ReadAll(forward.Body); err != nil || !bytes.Equal(body, tc.wire) {
				t.Fatalf("forwarded bytes changed: %q, %v", body, err)
			}
		})
	}
}
