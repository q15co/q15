package browser

import (
	"time"

	"github.com/q15co/q15/libs/chat-contract/browser/protocol"
)

func (s *Endpoint) watchEgressUnread(c *socketConn) {
	last := -1
	emit := func(count int) bool {
		if count == last {
			return true
		}
		if !c.enqueue(
			protocol.New(
				protocol.EgressUnread,
				"egress-unread",
				0,
				time.Now(),
				protocol.EgressUnreadPayload{Count: count},
			),
		) {
			c.stop()
			return false
		}
		last = count
		return true
	}
	for c.ctx.Err() == nil {
		_ = s.egressUnread(c.ctx, emit)
		if c.ctx.Err() != nil || !emit(0) || !retry(c.ctx) {
			return
		}
	}
}
