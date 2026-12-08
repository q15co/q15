package proxy

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	reviewConcurrentLimit = 4
	reviewStartInterval   = 500 * time.Millisecond
	reviewBurst           = 8
)

var errReviewCapacity = errors.New("egress review capacity exhausted")

type limitedReviewer struct {
	reviewer  Reviewer
	active    chan struct{}
	mu        sync.Mutex
	nextStart time.Time
}

func limitReviews(reviewer Reviewer) Reviewer {
	if reviewer == nil {
		return nil
	}
	return &limitedReviewer{reviewer: reviewer, active: make(chan struct{}, reviewConcurrentLimit)}
}

func (r *limitedReviewer) Review(ctx context.Context, input ReviewInput) (ReviewResult, error) {
	if err := ctx.Err(); err != nil {
		return ReviewResult{}, err
	}
	select {
	case r.active <- struct{}{}:
		defer func() { <-r.active }()
	default:
		return ReviewResult{}, errReviewCapacity
	}

	if !r.admit(time.Now()) {
		return ReviewResult{}, errReviewCapacity
	}
	return r.reviewer.Review(ctx, input)
}

// Admit spends one interval of capacity, accumulating up to a burst while idle.
func (r *limitedReviewer) admit(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	earliest := now.Add(-reviewBurst * reviewStartInterval)
	next := r.nextStart
	if next.Before(earliest) {
		next = earliest
	}
	next = next.Add(reviewStartInterval)
	if next.After(now) {
		return false
	}
	r.nextStart = next
	return true
}
