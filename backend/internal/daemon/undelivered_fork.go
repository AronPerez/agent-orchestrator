package daemon

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

// wireUndeliveredNotices lets Chat tell a sender that its message never
// arrived, in a terminal through sessions.
func wireUndeliveredNotices(chat *chatsvc.Service, sessions reportSemanticSession) error {
	ending, ok := sessions.(interface{ Archiving(domain.SessionID) bool })
	if !ok {
		return errors.New("wire undelivered notices: session manager cannot tell which sessions are ending")
	}
	chat.SetUndeliveredNotices(chatsvc.UndeliveredNotices{
		SendTerminal: func(ctx context.Context, id domain.SessionID, text, clientMessageID string) error {
			_, err := sessions.SendSemantic(ctx, id, text, clientMessageID)
			return errors.WithStack(err)
		},
		Archiving: ending.Archiving,
	})
	return nil
}
