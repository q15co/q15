package app

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

func TestApprovalSocketReadsReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approval.sock")
	want := []approval.Outcome{{ID: "test-hold", Status: "sent", UpstreamStatus: 201}}
	closeSocket, err := startApprovalSocket(t.Context(), path,
		func(context.Context, approval.EgressRequest) approval.EgressResult {
			t.Error("receipt lookup reached the approval handler")
			return approval.EgressResult{}
		},
		func(ids []string) []approval.Outcome {
			if !slices.Equal(ids, []string{"test-hold"}) {
				t.Errorf("lookup IDs = %v", ids)
			}
			return want
		},
		func(_ context.Context, emit func(int) bool) {
			if emit(1) {
				emit(0)
			}
		},
		make(chan error, 1),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeSocket)
	client := approval.NewClient(path)
	got, err := client.Outcomes(t.Context(), []string{"test-hold"})
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("outcomes = %v, err = %v", got, err)
	}
	var counts []int
	err = client.WatchUnread(t.Context(), func(count int) bool {
		counts = append(counts, count)
		return len(counts) < 2
	})
	if err != nil || !slices.Equal(counts, []int{1, 0}) {
		t.Fatalf("unread stream = %v, error = %v", counts, err)
	}

}

func TestApprovalSocketReadsLargePreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approval.sock")
	image := "iVBOR" + strings.Repeat("A", 512<<10)
	closeSocket, err := startApprovalSocket(t.Context(), path,
		func(context.Context, approval.EgressRequest) approval.EgressResult {
			return approval.EgressResult{
				Status: "details",
				Details: &approval.EgressDetails{
					Images:    []string{image},
					BodyBytes: 1234567,
					Partial:   true,
				},
			}
		}, nil, nil, make(chan error, 1),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeSocket)
	got, err := approval.NewClient(path).
		Review(t.Context(), approval.EgressRequest{Action: "inspect", ID: "image"})
	if err != nil || got.Details == nil || !got.Details.Partial ||
		got.Details.BodyBytes != 1234567 ||
		!slices.Equal(got.Details.Images, []string{image}) {
		t.Fatalf("inspect lost the preview: %v", err)
	}
}
