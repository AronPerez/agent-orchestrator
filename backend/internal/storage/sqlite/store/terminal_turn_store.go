package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// RecordTerminalTurnRequest stores what the user asked a Terminal UI agent. A
// request that arrives while the session's newest turn is still open on the
// same thread was queued behind it, so it joins that turn instead of starting
// another.
func (s *Store) RecordTerminalTurnRequest(ctx context.Context, turn domain.TerminalTurn) error {
	text := strings.TrimSpace(turn.UserRequest)
	if text == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "record terminal turn request", func(q *gen.Queries) error {
		joined, err := q.AppendTerminalTurnRequest(ctx, gen.AppendTerminalTurnRequestParams{
			UserRequest: text, SessionID: string(turn.SessionID),
			Harness: string(turn.Harness), NativeSessionID: turn.NativeSessionID,
		})
		if err != nil || joined > 0 {
			return err
		}
		return insertTerminalTurn(ctx, q, turn, text)
	})
}

// RecordTerminalTurnDelivery stores another session's message as its own turn, only when no turn is open.
func (s *Store) RecordTerminalTurnDelivery(ctx context.Context, turn domain.TerminalTurn) error {
	text := strings.TrimSpace(turn.UserRequest)
	if text == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "record terminal turn delivery", func(q *gen.Queries) error {
		open, err := q.OpenTerminalTurnRequest(ctx, gen.OpenTerminalTurnRequestParams{
			SessionID: string(turn.SessionID), Harness: string(turn.Harness), NativeSessionID: turn.NativeSessionID,
		})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return insertTerminalTurn(ctx, q, turn, text)
		case err != nil || (open.UserRequest == text && open.RequestedAt.Equal(turn.RequestedAt)):
			// The same text and time on the open turn is this signal sent again.
			return err
		}
		// The running turn's reply would pass for this message's, so only end its record.
		return q.CloseTerminalTurn(ctx, gen.CloseTerminalTurnParams{
			RespondedAt: sql.NullTime{Time: turn.RequestedAt, Valid: true}, SessionID: string(turn.SessionID),
		})
	})
}

func insertTerminalTurn(ctx context.Context, q *gen.Queries, turn domain.TerminalTurn, text string) error {
	if err := q.InsertTerminalTurn(ctx, gen.InsertTerminalTurnParams{
		SessionID: string(turn.SessionID), Harness: string(turn.Harness),
		NativeSessionID: turn.NativeSessionID, UserRequest: text, RequestedAt: turn.RequestedAt,
	}); err != nil {
		return err
	}
	return q.TrimTerminalTurns(ctx, gen.TrimTerminalTurnsParams{
		SessionID: string(turn.SessionID), Keep: domain.TerminalTurnRetention,
	})
}

// RecordTerminalTurnResponse closes the session's newest turn with the agent's
// final message. A stop with no open turn has nothing to answer and is ignored.
func (s *Store) RecordTerminalTurnResponse(ctx context.Context, id domain.SessionID, response string, at time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.CloseTerminalTurn(ctx, gen.CloseTerminalTurnParams{
		AgentResponse: strings.TrimSpace(response), RespondedAt: sql.NullTime{Time: at, Valid: true}, SessionID: string(id),
	}); err != nil {
		return errors.Errorf("record terminal turn response: %w", err)
	}
	return nil
}

// RecordTerminalTurnInterrupt ends the open turn unanswered, unless its request is newer than the interrupt.
func (s *Store) RecordTerminalTurnInterrupt(ctx context.Context, id domain.SessionID, harness domain.AgentHarness, at time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "record terminal turn interrupt", func(q *gen.Queries) error {
		open, err := q.OpenTerminalTurnRequest(ctx, gen.OpenTerminalTurnRequestParams{SessionID: string(id), Harness: string(harness)})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil || open.RequestedAt.After(at):
			return err
		}
		return q.CloseTerminalTurn(ctx, gen.CloseTerminalTurnParams{
			RespondedAt: sql.NullTime{Time: at, Valid: true}, SessionID: string(id),
		})
	})
}

// ListTerminalTurns returns a session's stored terminal turns, oldest first.
func (s *Store) ListTerminalTurns(ctx context.Context, id domain.SessionID) ([]domain.HandoffTurn, error) {
	rows, err := s.qr.ListTerminalTurns(ctx, string(id))
	if err != nil {
		return nil, errors.Errorf("list terminal turns: %w", err)
	}
	turns := make([]domain.HandoffTurn, len(rows))
	for index, row := range rows {
		turns[index] = domain.HandoffTurn{UserRequest: row.UserRequest, AgentResponse: row.AgentResponse, At: row.RequestedAt, Harness: domain.AgentHarness(row.Harness)}
	}
	return turns, nil
}

// DeleteTerminalTurnsForThread removes the turns of one provider thread after
// its history was imported into the conversation tables, so a turn never sits
// in both stores. Rows recorded before the hook reported a thread id match on
// the provider alone. Other providers' turns were not imported and stay.
func (s *Store) DeleteTerminalTurnsForThread(ctx context.Context, id domain.SessionID, harness domain.AgentHarness, nativeSessionID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.DeleteTerminalTurnsForThread(ctx, gen.DeleteTerminalTurnsForThreadParams{
		SessionID: string(id), Harness: string(harness), NativeSessionID: nativeSessionID,
	}); err != nil {
		return errors.Errorf("delete imported terminal turns: %w", err)
	}
	return nil
}
