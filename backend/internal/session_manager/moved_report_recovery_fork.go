package sessionmanager

import (
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// MovedQueueHasTurn reports whether the readable move queue contains the source turn.
func MovedQueueHasTurn(dataDir string, session domain.SessionID, turn string) bool {
	m := &Manager{dataDir: dataDir}
	queue, err := m.readMovedQueue(session)
	return err == nil && slices.ContainsFunc(queue.Messages, func(message domain.SessionTransferMessage) bool {
		return message.SourceTurnID != "" && message.SourceTurnID == turn
	})
}
