package store

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// HoldWriterForTest takes the single writer until the returned func runs.
func (s *Store) HoldWriterForTest() func() {
	s.writeMu.Lock()
	return s.writeMu.Unlock
}

// InsertRawTrackerIntakeHandledForTest bypasses write-side normalization to
// model rows created by the migration from legacy sessions.issue_id values.
func (s *Store) InsertRawTrackerIntakeHandledForTest(ctx context.Context, projectID, issueID, sessionID string, at time.Time) error {
	return s.qw.RecordTrackerIntakeHandled(ctx, gen.RecordTrackerIntakeHandledParams{
		ProjectID: projectID, IssueID: issueID, SessionID: sessionID, RecordedAt: at,
	})
}

// TerminalActivityStatus is what settling a turn writes over its running rows.
var TerminalActivityStatus = terminalActivityStatus

// DropRecommendWhyForTest rewrites a call's read model as a daemon from before
// the reason for a recommendation stored it: without the field.
func (s *Store) DropRecommendWhyForTest(ctx context.Context, callID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.ExecContext(ctx, `UPDATE decision_calls SET body = json_remove(body, '$.raised.recommendWhy') WHERE call_id = ?`, callID)
	return err
}

// ExecForTest changes the database past the store's own rules.
func (s *Store) ExecForTest(ctx context.Context, query string, args ...any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.ExecContext(ctx, query, args...)
	return err
}
