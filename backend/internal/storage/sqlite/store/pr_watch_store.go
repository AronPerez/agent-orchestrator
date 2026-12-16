package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// UpsertPendingPRWatch stores a watch, or replaces the text and expiry of the
// session's pending watch on the same pull request, which keeps its id.
func (s *Store) UpsertPendingPRWatch(ctx context.Context, w domain.PRWatch) (domain.PRWatch, error) {
	if w.ID == "" || w.SessionID == "" || w.PRURL == "" {
		return domain.PRWatch{}, errors.Errorf("pr watch id, session and url are required")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	row, err := s.qw.UpsertPendingPRWatch(ctx, gen.UpsertPendingPRWatchParams{
		ID: w.ID, SessionID: string(w.SessionID), ProjectID: string(w.ProjectID), SessionName: w.SessionName,
		PRURL: w.PRURL, PRNumber: int64(w.PRNumber), Say: w.Say,
		CreatedAt: w.CreatedAt.UTC(), ExpiresAt: w.ExpiresAt.UTC(),
	})
	if err != nil {
		return domain.PRWatch{}, errors.Errorf("store pr watch on %s: %w", w.PRURL, err)
	}
	return prWatchFromGen(row), nil
}

// GetPRWatch returns one watch by id.
func (s *Store) GetPRWatch(ctx context.Context, id string) (domain.PRWatch, bool, error) {
	row, err := s.qr.GetPRWatch(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PRWatch{}, false, nil
	}
	if err != nil {
		return domain.PRWatch{}, false, errors.Errorf("get pr watch %s: %w", id, err)
	}
	return prWatchFromGen(row), true, nil
}

// ListPRWatchesBySession returns a session's pending watches, then its fired
// ones when includeFired is set, newest first.
func (s *Store) ListPRWatchesBySession(ctx context.Context, id domain.SessionID, includeFired bool) ([]domain.PRWatch, error) {
	rows, err := s.qr.ListPRWatchesBySession(ctx, gen.ListPRWatchesBySessionParams{SessionID: string(id), IncludeFired: includeFired})
	if err != nil {
		return nil, errors.Errorf("list pr watches of %s: %w", id, err)
	}
	return prWatchesFromGen(rows), nil
}

// DeletePendingPRWatch removes a session's watch that has not fired.
func (s *Store) DeletePendingPRWatch(ctx context.Context, sessionID domain.SessionID, id string) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.DeletePendingPRWatch(ctx, gen.DeletePendingPRWatchParams{ID: id, SessionID: string(sessionID)})
	if err != nil {
		return false, errors.Errorf("delete pr watch %s: %w", id, err)
	}
	return n > 0, nil
}

// ListPendingPRWatches returns every watch that has not fired.
func (s *Store) ListPendingPRWatches(ctx context.Context) ([]domain.PRWatch, error) {
	rows, err := s.qr.ListPendingPRWatches(ctx)
	if err != nil {
		return nil, errors.Errorf("list pending pr watches: %w", err)
	}
	return prWatchesFromGen(rows), nil
}

// ListPendingPRWatchIDsByURL returns the ids of the watches on url that have not fired.
func (s *Store) ListPendingPRWatchIDsByURL(ctx context.Context, url string) ([]string, error) {
	ids, err := s.qr.ListPendingPRWatchIDsByURL(ctx, url)
	if err != nil {
		return nil, errors.Errorf("list pending pr watches on %s: %w", url, err)
	}
	return ids, nil
}

// FirePRWatch records why a watch fired. Only the first call for a watch
// succeeds; later calls report false.
func (s *Store) FirePRWatch(ctx context.Context, id string, outcome domain.PRWatchOutcome, at time.Time) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.FirePRWatch(ctx, gen.FirePRWatchParams{ID: id, Outcome: string(outcome), FiredAt: sql.NullTime{Time: at.UTC(), Valid: true}})
	if err != nil {
		return false, errors.Errorf("fire pr watch %s: %w", id, err)
	}
	return n > 0, nil
}

// ListUndeliveredPRWatches returns fired watches whose message is still owed.
func (s *Store) ListUndeliveredPRWatches(ctx context.Context) ([]domain.PRWatch, error) {
	rows, err := s.qr.ListUndeliveredPRWatches(ctx)
	if err != nil {
		return nil, errors.Errorf("list undelivered pr watches: %w", err)
	}
	return prWatchesFromGen(rows), nil
}

// FinishPRWatchDelivery records where a fired watch's message went, or that it
// found no session. Only the first call for a watch succeeds.
func (s *Store) FinishPRWatchDelivery(ctx context.Context, id string, delivery domain.PRWatchDelivery, to domain.SessionID, fallback bool, at time.Time) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.FinishPRWatchDelivery(ctx, gen.FinishPRWatchDeliveryParams{
		ID: id, Delivery: string(delivery), DeliveredAt: sql.NullTime{Time: at.UTC(), Valid: true},
		DeliveredTo: string(to), DeliveryFallback: fallback,
	})
	if err != nil {
		return false, errors.Errorf("finish pr watch delivery %s: %w", id, err)
	}
	return n > 0, nil
}

// ListProjectPRURLsByNumber returns the URLs of the project's tracked pull
// requests with this number, one per repository.
func (s *Store) ListProjectPRURLsByNumber(ctx context.Context, project domain.ProjectID, number int) ([]string, error) {
	urls, err := s.qr.ListProjectPRURLsByNumber(ctx, gen.ListProjectPRURLsByNumberParams{Number: int64(number), ProjectID: &project})
	if err != nil {
		return nil, errors.Errorf("list %s pull requests numbered %d: %w", project, number, err)
	}
	return urls, nil
}

func prWatchesFromGen(rows []gen.PRWatch) []domain.PRWatch {
	out := make([]domain.PRWatch, len(rows))
	for i, row := range rows {
		out[i] = prWatchFromGen(row)
	}
	return out
}

func prWatchFromGen(row gen.PRWatch) domain.PRWatch {
	return domain.PRWatch{
		ID: row.ID, SessionID: domain.SessionID(row.SessionID), ProjectID: domain.ProjectID(row.ProjectID),
		SessionName: row.SessionName, PRURL: row.PRURL, PRNumber: int(row.PRNumber), Say: row.Say,
		CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt, FiredAt: nullTimeToTimePtr(row.FiredAt),
		Outcome: domain.PRWatchOutcome(row.Outcome), Delivery: domain.PRWatchDelivery(row.Delivery),
		DeliveredAt: nullTimeToTimePtr(row.DeliveredAt), DeliveredTo: domain.SessionID(row.DeliveredTo),
		DeliveryFallback: row.DeliveryFallback,
	}
}
