package proxy

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReviewStartBudget(t *testing.T) {
	now := time.Now()
	reviewer := &limitedReviewer{}
	for range reviewBurst {
		if !reviewer.admit(now) {
			t.Fatal("idle reviewer did not admit its full burst")
		}
	}
	if reviewer.admit(now) || reviewer.admit(now.Add(reviewStartInterval-time.Millisecond)) {
		t.Fatal("start budget refilled before one interval elapsed")
	}
	if !reviewer.admit(now.Add(reviewStartInterval)) ||
		reviewer.admit(now.Add(reviewStartInterval)) {
		t.Fatal("one elapsed interval should admit exactly one call")
	}
}

func TestReviewCapacityRejectsExcessConcurrentWork(t *testing.T) {
	started := make(chan struct{}, reviewConcurrentLimit)
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reviewer := limitReviews(
		reviewerFunc(func(ctx context.Context, _ ReviewInput) (ReviewResult, error) {
			started <- struct{}{}
			select {
			case <-release:
				return ReviewResult{Recommendation: ReviewAllow}, nil
			case <-ctx.Done():
				return ReviewResult{}, ctx.Err()
			}
		}),
	)
	results := make(chan error, reviewConcurrentLimit)
	for range reviewConcurrentLimit {
		go func() {
			_, err := reviewer.Review(ctx, ReviewInput{})
			results <- err
		}()
	}
	for range reviewConcurrentLimit {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("reviewer did not start admitted work")
		}
	}
	if _, err := reviewer.Review(ctx, ReviewInput{}); !errors.Is(err, errReviewCapacity) {
		t.Fatalf("concurrent admission returned %v", err)
	}
	close(release)
	for range reviewConcurrentLimit {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if got, err := reviewer.Review(ctx, ReviewInput{}); err != nil ||
		got.Recommendation != ReviewAllow {
		t.Fatalf("completed calls did not release capacity: %v, %v", got, err)
	}
}
