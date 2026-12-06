package proxy

import (
	"context"
	"time"
)

// signalUnreadChange requires the approval queue lock.
func (queue *pendingApprovals) signalUnreadChange() {
	if queue.changed != nil {
		close(queue.changed)
		queue.changed = nil
	}
}

// WatchApprovalUnread streams the unread count without revealing any request details.
func (s *Server) WatchApprovalUnread(ctx context.Context, emit func(int) bool) {
	last := -1
	queue := &s.approvals
	for ctx.Err() == nil {
		count, changed := queue.unreadSnapshot()
		if changed == nil || (count != last && !emit(count)) {
			return
		}
		last = count
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func (queue *pendingApprovals) unreadSnapshot() (int, <-chan struct{}) {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if queue.closed {
		return 0, nil
	}
	if queue.changed == nil {
		queue.changed = make(chan struct{})
	}
	now := time.Now()
	var count int
	for _, pending := range queue.requests {
		if !pending.seen && now.Before(pending.entry.ExpiresAt) {
			count++
		}
	}
	return count, queue.changed
}
