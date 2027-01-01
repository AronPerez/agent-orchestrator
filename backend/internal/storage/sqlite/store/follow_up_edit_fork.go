package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
	"github.com/aoagents/agent-orchestrator/backend/pkg/prwatch"
)

// EditOrchestratorFollowUp changes the text, time and awaited event of the open follow-up before to those of after in one
// step. It returns domain.ErrFollowUpNotOpen when it fired or was removed, and domain.ErrFollowUpChanged when it is no
// longer as before. What a PR watch saw is kept unless its event changed.
func (s *Store) EditOrchestratorFollowUp(ctx context.Context, before, after domain.OrchestratorFollowUp) (domain.OrchestratorFollowUp, error) {
	if err := after.Validate(); err != nil {
		return domain.OrchestratorFollowUp{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var saved domain.OrchestratorFollowUp
	err := s.inTx(ctx, "edit follow-up", func(q *gen.Queries) error {
		row, err := q.GetOrchestratorFollowUp(ctx, before.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrFollowUpNotOpen
		}
		if err != nil {
			return err
		}
		now := followUpFromGen(row)
		if now.Status != domain.FollowUpOpen {
			return domain.ErrFollowUpNotOpen
		}
		if now.Instruction != before.Instruction || !now.DueAt.Equal(before.DueAt) || now.MatchState != before.MatchState || now.MatchEvent != before.MatchEvent {
			return domain.ErrFollowUpChanged
		}
		seen := now.PRSeen
		if after.MatchEvent != now.MatchEvent {
			seen = after.PRSeen
			if err := refuseSamePRWatch(ctx, q, after); err != nil {
				return err
			}
		}
		row, err = q.EditOrchestratorFollowUp(ctx, gen.EditOrchestratorFollowUpParams{
			Instruction: after.Instruction, DueAt: nullTime(after.DueAt.UTC()), MatchState: after.MatchState,
			MatchEvent: string(after.MatchEvent), PRSeen: seen, ID: before.ID,
		})
		if err != nil {
			return errors.Errorf("edit follow-up %s: %w", before.ID, err)
		}
		saved = followUpFromGen(row)
		return nil
	})
	return saved, err
}

func refuseSamePRWatch(ctx context.Context, q *gen.Queries, f domain.OrchestratorFollowUp) error {
	open, err := q.ListOpenOrchestratorPRWatchesByProject(ctx, string(f.ProjectID))
	if err != nil {
		return err
	}
	ref, _ := domain.ParsePRWatchRef(f.RelatedRef)
	for _, other := range open {
		otherRef, _ := domain.ParsePRWatchRef(other.RelatedRef)
		if other.ID != f.ID && samePRWatch(other, f) && otherRef.Key() == ref.Key() {
			return domain.ErrDuplicatePRWatch
		}
	}
	return nil
}

func samePRWatch(other gen.OrchestratorFollowUp, f domain.OrchestratorFollowUp) bool {
	return other.ProjectID == string(f.ProjectID) && other.MatchEvent == string(f.MatchEvent) &&
		(f.MatchEvent != domain.PRWatchNeedsUser || ownPRWatch(domain.FollowUpRequester(other.RequestedBy)) == ownPRWatch(f.RequestedBy))
}

// SatisfyPRWatch ends f, a PR watch as it was read, unless it was changed since.
func (s *Store) SatisfyPRWatch(ctx context.Context, f domain.OrchestratorFollowUp, at time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SatisfyOrchestratorPRWatch(ctx, gen.SatisfyOrchestratorPRWatchParams{
		ClosedAt: nullTime(at.UTC()), ID: f.ID, MatchEvent: string(f.MatchEvent), Instruction: f.Instruction,
	}); err != nil {
		return errors.Errorf("end PR watch %s: %w", f.ID, err)
	}
	return nil
}

// DismissPRWatch cancels an open needs_user watch for the user, so that it is not set again for the worker on its PR.
// False when it was not open.
func (s *Store) DismissPRWatch(ctx context.Context, id string, at time.Time) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var n int64
	err := s.inTx(ctx, "dismiss PR watch", func(q *gen.Queries) error {
		row, err := q.GetOrchestratorFollowUp(ctx, id)
		if err != nil {
			return err
		}
		n, err = q.DismissOrchestratorPRWatch(ctx, gen.DismissOrchestratorPRWatchParams{
			ClosedAt: nullTime(at.UTC()), PRSeen: withDismissed(row.PRSeen, true), ID: id,
		})
		return err
	})
	if err != nil {
		return false, errors.Errorf("dismiss PR watch %s: %w", id, err)
	}
	return n > 0, nil
}

func withDismissed(stored string, dismissed bool) string {
	var seen prwatch.Seen
	if stored != "" && json.Unmarshal([]byte(stored), &seen) != nil {
		seen = prwatch.Seen{}
	}
	if seen.Dismissed == dismissed {
		return stored
	}
	seen.Dismissed = dismissed
	data, err := json.Marshal(seen)
	if err != nil {
		return stored
	}
	return string(data)
}

// AttachPRWatch turns PR watch on for a project's orchestrator and leaves the rest of its identity as it is.
func (s *Store) AttachPRWatch(ctx context.Context, id domain.ProjectID) error {
	_, err := s.updateProjectIdentity(ctx, string(id), "attach PR watch", func(config *domain.ProjectConfig) (bool, error) {
		changed := !config.Identity.PRWatch
		config.Identity.PRWatch = true
		return changed, nil
	})
	return err
}
