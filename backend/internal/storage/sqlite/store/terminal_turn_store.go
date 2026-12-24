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
// another. Under that turn's provider turn id it arrived during the turn, and is
// kept apart so the turn's request still reads as it was sent.
func (s *Store) RecordTerminalTurnRequest(ctx context.Context, turn domain.TerminalTurn) error {
	text := strings.TrimSpace(turn.UserRequest)
	if text == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "record terminal turn request", func(q *gen.Queries) error {
		if turn.ProviderTurnID != "" {
			open, err := openTerminalTurn(ctx, q, turn)
			switch {
			case err != nil && !errors.Is(err, sql.ErrNoRows):
				return err
			case sentDuringTurn(open, turn):
				if sameTerminalSignal(open, turn, text) {
					return nil
				}
				return q.AppendTerminalTurnFollowUp(ctx, gen.AppendTerminalTurnFollowUpParams{
					FollowUpRequest: text, SessionID: string(turn.SessionID),
				})
			}
		}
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

// RecordTerminalTurnDelivery stores another session's message as its own turn,
// only when no turn is open. With no text (AO's own message) it only ends the
// open turn's record. A message under the open turn's provider turn id arrived
// during that turn and changes nothing.
func (s *Store) RecordTerminalTurnDelivery(ctx context.Context, turn domain.TerminalTurn) error {
	text := strings.TrimSpace(turn.UserRequest)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "record terminal turn delivery", func(q *gen.Queries) error {
		open, err := openTerminalTurn(ctx, q, turn)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if text != "" {
				return insertTerminalTurn(ctx, q, turn, text)
			}
		case err != nil:
			return err
		case sentDuringTurn(open, turn), sameTerminalSignal(open, turn, text):
			return nil
		}
		// The running turn's reply would pass for this message's, so only end its record.
		ended := gen.CloseTerminalTurnParams{
			RespondedAt: sql.NullTime{Time: turn.RequestedAt, Valid: true}, SessionID: string(turn.SessionID),
		}
		if err := q.CloseTerminalTurn(ctx, ended); err != nil || turn.ProviderTurnID == "" {
			return err
		}
		// Note the running turn's id, so a request that arrives later in it is
		// not taken to have opened it.
		noted, err := q.SetTerminalTurnPromptID(ctx, gen.SetTerminalTurnPromptIDParams{
			ProviderTurnID: turn.ProviderTurnID, SessionID: string(turn.SessionID),
		})
		if err != nil || noted > 0 {
			return err
		}
		// With no turn yet, an empty ended one holds it. History leaves it out.
		if err := insertTerminalTurn(ctx, q, turn, ""); err != nil {
			return err
		}
		return q.CloseTerminalTurn(ctx, ended)
	})
}

// openTerminalTurn is the session's newest turn while it is still open on turn's thread.
func openTerminalTurn(ctx context.Context, q *gen.Queries, turn domain.TerminalTurn) (gen.OpenTerminalTurnRequestRow, error) {
	return q.OpenTerminalTurnRequest(ctx, gen.OpenTerminalTurnRequestParams{
		SessionID: string(turn.SessionID), Harness: string(turn.Harness), NativeSessionID: turn.NativeSessionID,
	})
}

// sentDuringTurn reports that turn's message arrived while the open turn was
// running: the agent gave it that turn's id.
func sentDuringTurn(open gen.OpenTerminalTurnRequestRow, turn domain.TerminalTurn) bool {
	return turn.ProviderTurnID != "" && open.ProviderTurnID == turn.ProviderTurnID
}

// sameTerminalSignal reports that the open turn's own prompt signal was sent
// again: the same text and time.
func sameTerminalSignal(open gen.OpenTerminalTurnRequestRow, turn domain.TerminalTurn, text string) bool {
	return open.UserRequest == text && open.RequestedAt.Equal(turn.RequestedAt)
}

func insertTerminalTurn(ctx context.Context, q *gen.Queries, turn domain.TerminalTurn, text string) error {
	// An id the newest turn already holds means this message arrived during a
	// running turn it did not open, so it is kept without one.
	newest, err := q.NewestTerminalTurnPromptID(ctx, string(turn.SessionID))
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	case newest == turn.ProviderTurnID:
		turn.ProviderTurnID = ""
	}
	if err := q.InsertTerminalTurn(ctx, gen.InsertTerminalTurnParams{
		SessionID: string(turn.SessionID), Harness: string(turn.Harness),
		NativeSessionID: turn.NativeSessionID, UserRequest: text, RequestedAt: turn.RequestedAt,
		ProviderTurnID: turn.ProviderTurnID,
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
		turns[index] = domain.HandoffTurn{UserRequest: row.UserRequest, AgentResponse: row.AgentResponse, At: row.RequestedAt, Harness: domain.AgentHarness(row.Harness), FollowUps: row.FollowUpRequest}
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
