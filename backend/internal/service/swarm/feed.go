package swarm

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// MaxFeedPageSize is the most entries one page of a feed holds.
const MaxFeedPageSize = 200

const feedPageSize = 100

// Feed returns a page of what one swarm's sessions said, newest first. It reads
// the swarm as Get does, so another project's swarm is not found.
func (s *Service) Feed(ctx context.Context, caller domain.SessionID, project domain.ProjectID, id, cursor string, limit int64) (domain.SwarmFeed, error) {
	feed := domain.SwarmFeed{Entries: []domain.SwarmFeedEntry{}}
	swarm, err := s.Get(ctx, caller, project, id)
	if err != nil {
		return feed, err
	}
	query := domain.SwarmFeedQuery{ProjectID: swarm.ProjectID, From: swarm.RequestedAt, Until: swarm.EndedAt}
	if cursor != "" {
		after, err := decodeCursor(cursor)
		if err != nil {
			return feed, err
		}
		query.AfterAt, query.AfterID = after.RequestedAt, after.ID
	}
	if limit <= 0 {
		limit = feedPageSize
	}
	limit = min(limit, MaxFeedPageSize)
	query.Limit = limit + 1 // one more shows whether another page follows

	// names covers a session that was deleted; other is who also has other work.
	names, other := map[domain.SessionID]string{}, map[domain.SessionID]bool{}
	lineage, err := s.store.SwarmGoalLineage(ctx, swarm.TurnID)
	if err != nil {
		return feed, err
	}
	goal, err := s.feedGoal(ctx, swarm, lineage)
	if err != nil {
		return feed, err
	}
	query.Speakers = appendSession(appendSession(query.Speakers, swarm.RecipientSessionID), swarm.SentToSessionID)
	for _, turn := range lineage {
		query.Speakers = appendSession(query.Speakers, goal.turns[turn].SessionID)
	}
	orchestrators := slices.Clone(query.Speakers) // who held the goal
	for _, worker := range swarm.Workers {
		if worker.SessionID == "" {
			continue
		}
		query.Speakers = appendSession(query.Speakers, worker.SessionID)
		names[worker.SessionID] = worker.Name
		if worker.Reused {
			query.Reused = append(query.Reused, worker.SessionID)
			other[worker.SessionID] = true
		}
	}
	query.Members = query.Speakers
	if asker := swarm.AskedBySessionID; asker != "" {
		query.Members = appendSession(slices.Clone(query.Speakers), asker)
		names[asker], other[asker] = swarm.AskedByName, true
	}
	if err := s.markOtherWork(ctx, swarm, goal, other); err != nil {
		return feed, err
	}

	entries, err := s.store.SwarmFeedRows(ctx, query)
	if err != nil {
		return feed, err
	}
	slices.SortFunc(entries, func(a, b domain.SwarmFeedEntry) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.ID, a.ID))
	})
	if int64(len(entries)) > limit {
		entries = entries[:limit]
		last := entries[limit-1]
		feed.NextCursor = encodeCursor(last.At, last.ID)
	}
	now := s.now()
	for i := range entries {
		entry := &entries[i]
		for _, party := range []*domain.SwarmFeedParty{&entry.From, entry.To} {
			if party == nil {
				continue
			}
			party.Name = cmp.Or(party.Name, names[party.SessionID])
			entry.MayBeOtherWork = entry.MayBeOtherWork || other[party.SessionID]
		}
		// An orchestrator's own question or report from outside the goal's turns
		// may be about another goal it holds.
		asks := entry.Kind == domain.SwarmEntryQuestion || entry.Kind == domain.SwarmEntryReport
		if asks && slices.Contains(orchestrators, entry.From.SessionID) && !goal.during(entry.At, now) {
			entry.MayBeOtherWork = true
		}
	}
	feed.Entries = append(feed.Entries, entries...)
	feed.Gaps, err = s.feedGaps(ctx, swarm, query.Members)
	return feed, err
}

// feedGoal is the goal's holder and turns as a feed reads them: what the live
// status names, with the stored retries. A status that cannot be read, as after a
// switch to terminal mode, leaves the stored ones, so the feed stays readable.
func (s *Service) feedGoal(ctx context.Context, swarm domain.Swarm, lineage []string) (goalRead, error) {
	goal, err := s.readGoal(ctx, swarm)
	if err != nil {
		goal = goalRead{holder: swarm.RecipientSessionID, turnIDs: []string{swarm.TurnID}}
	}
	for _, id := range lineage {
		goal.turnIDs = appendNew(goal.turnIDs, id)
	}
	goal.turns, err = s.store.SwarmTurns(ctx, goal.turnIDs)
	return goal, err
}

// markOtherWork adds to other each started worker that was also given other
// work before the swarm ended, by the same test its usage totals use. The goal's
// holder nearly always has other work, so it is judged entry by entry instead.
func (s *Service) markOtherWork(ctx context.Context, swarm domain.Swarm, goal goalRead, other map[domain.SessionID]bool) error {
	members := startedMembers(swarm.Workers, goal.holder)
	for _, worker := range swarm.Workers {
		if worker.SessionID == "" || worker.Reused || worker.SessionID == goal.holder {
			continue
		}
		outside, err := s.sentOtherWork(ctx, worker.SessionID, goal, members, swarm.EndedAt)
		if err != nil {
			return err
		}
		if outside {
			other[worker.SessionID] = true
		}
	}
	return nil
}

// feedGaps says what the feed of an old swarm can no longer show.
func (s *Service) feedGaps(ctx context.Context, swarm domain.Swarm, members []domain.SessionID) (domain.SwarmFeedGaps, error) {
	gaps := domain.SwarmFeedGaps{DeletedSessions: []domain.SessionID{}}
	for _, id := range members {
		_, found, err := s.store.GetSession(ctx, id)
		if err != nil {
			return gaps, err
		}
		if !found {
			gaps.DeletedSessions = append(gaps.DeletedSessions, id)
		}
	}
	project, found, err := s.store.GetProject(ctx, string(swarm.ProjectID))
	if err != nil || !found {
		return gaps, err
	}
	kept := time.Duration(project.Config.Retention.ReportsDaysOrDefault()) * 24 * time.Hour
	gaps.ReportsMayBeMissing = swarm.RequestedAt.Before(s.now().Add(-kept))
	return gaps, nil
}

func appendSession(ids []domain.SessionID, id domain.SessionID) []domain.SessionID {
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	return append(ids, id)
}
