package review

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// WakeReviewer starts an idle-stopped reviewer again with its earlier conversation.
// Any other reviewer that is not running stays as it is.
func (e *Engine) WakeReviewer(ctx context.Context, review domain.Review) error {
	if err := e.waitForChatRecovery(ctx); err != nil {
		return err
	}
	return e.restoreRecoverableChatReviewer(ctx, review, true)
}

func sleeps(review domain.Review) bool {
	return review.IdleStoppedAt != nil && review.InterfaceMode == domain.ReviewerInterfaceChat
}

func (m *workerLock) beginWake(ctx context.Context) (context.Context, func()) {
	m.wakeMu.Lock()
	defer m.wakeMu.Unlock()
	if m.ending != 0 {
		return ctx, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	m.cancelWake = cancel
	return ctx, func() {
		cancel()
		m.wakeMu.Lock()
		m.cancelWake = nil
		m.wakeMu.Unlock()
	}
}

func (m *workerLock) stopWakes() func() {
	m.wakeMu.Lock()
	m.ending++
	if m.cancelWake != nil {
		m.cancelWake()
	}
	m.wakeMu.Unlock()
	return func() {
		m.wakeMu.Lock()
		m.ending--
		m.wakeMu.Unlock()
	}
}
