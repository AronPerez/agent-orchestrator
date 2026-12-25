package store

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// SwarmGoalHolders returns every session that held the goal's turn or a retry of it.
func (s *Store) SwarmGoalHolders(ctx context.Context, turnID string) ([]domain.SessionID, error) {
	holders, err := s.qr.SelectSwarmGoalHolders(ctx, turnID)
	if err != nil {
		return nil, errors.Errorf("read the holders of goal turn %s: %w", turnID, err)
	}
	return holders, nil
}

// SwarmFeedRows returns the newest entries of each source that query selects, up
// to its limit for each, in no order across sources.
func (s *Store) SwarmFeedRows(ctx context.Context, query domain.SwarmFeedQuery) ([]domain.SwarmFeedEntry, error) {
	members, err := jsonList(query.Members)
	if err != nil {
		return nil, err
	}
	speakers, err := jsonList(query.Speakers)
	if err != nil {
		return nil, err
	}
	reused, err := jsonList(query.Reused)
	if err != nil {
		return nil, err
	}
	var until any
	if query.Until != nil {
		until = query.Until.UTC()
	}
	since, afterAt, project := query.From.UTC(), query.AfterAt.UTC(), query.ProjectID

	var entries []domain.SwarmFeedEntry
	messages, err := s.qr.SelectSwarmFeedMessages(ctx, gen.SelectSwarmFeedMessagesParams{
		Members: members, ProjectID: &project, Since: since, Until: until, AfterID: query.AfterID, AfterAt: afterAt, RowLimit: query.Limit,
	})
	if err != nil {
		return nil, errors.Errorf("read swarm messages: %w", err)
	}
	for _, row := range messages {
		kind := domain.SwarmEntryMessage
		if row.IsBrief != 0 {
			kind = domain.SwarmEntryAssignment
		}
		entries = append(entries, domain.SwarmFeedEntry{
			ID: "message:" + row.ID, At: row.CreatedAt, Kind: kind,
			From: domain.SwarmFeedParty{SessionID: domain.SessionID(row.SenderSessionID), Name: row.FromName},
			To:   &domain.SwarmFeedParty{SessionID: row.HandledBySessionID, Name: row.ToName},
			Text: row.Body, Truncated: row.Truncated != 0,
			Chat: &domain.SwarmChatRef{SessionID: domain.SessionID(row.ChatSessionID), Sequence: row.Sequence},
		})
	}
	steers, err := s.qr.SelectSwarmFeedSteers(ctx, gen.SelectSwarmFeedSteersParams{
		Members: members, ProjectID: &project, Since: since, Until: until, AfterID: query.AfterID, AfterAt: afterAt, RowLimit: query.Limit,
	})
	if err != nil {
		return nil, errors.Errorf("read swarm steers: %w", err)
	}
	for _, row := range steers {
		entries = append(entries, domain.SwarmFeedEntry{
			ID: "steer:" + row.ID, At: row.CreatedAt, Kind: domain.SwarmEntryMessage,
			From: domain.SwarmFeedParty{SessionID: domain.SessionID(row.SenderSessionID), Name: row.FromName},
			To:   &domain.SwarmFeedParty{SessionID: row.HandledBySessionID, Name: row.ToName},
			Text: row.Body, Truncated: row.Truncated != 0,
			Chat: &domain.SwarmChatRef{SessionID: domain.SessionID(row.ChatSessionID), Sequence: row.Sequence},
		})
	}
	questions, err := s.qr.SelectSwarmFeedQuestions(ctx, gen.SelectSwarmFeedQuestionsParams{
		Speakers: speakers, ProjectID: &project, Since: since, Until: until, AfterID: query.AfterID, AfterAt: afterAt, RowLimit: query.Limit,
	})
	if err != nil {
		return nil, errors.Errorf("read swarm questions: %w", err)
	}
	for _, row := range questions {
		entries = append(entries, domain.SwarmFeedEntry{
			ID: "question:" + row.ID, At: row.CreatedAt, Kind: domain.SwarmEntryQuestion,
			From: domain.SwarmFeedParty{SessionID: row.HandledBySessionID, Name: row.FromName},
			Text: row.Body, Truncated: row.Truncated != 0, State: string(row.Status),
			Chat: &domain.SwarmChatRef{SessionID: domain.SessionID(row.ChatSessionID), Sequence: row.Sequence},
		})
	}
	reports, err := s.qr.SelectSwarmFeedReports(ctx, gen.SelectSwarmFeedReportsParams{
		Speakers: speakers, Members: members, Reused: reused, ProjectID: string(project),
		Since: since, Until: until, AfterID: query.AfterID, AfterAt: afterAt, RowLimit: query.Limit,
	})
	if err != nil {
		return nil, errors.Errorf("read swarm reports: %w", err)
	}
	for _, row := range reports {
		entry := domain.SwarmFeedEntry{
			ID: "report:" + row.ID, At: row.CreatedAt, Kind: domain.SwarmEntryReport,
			From: domain.SwarmFeedParty{SessionID: domain.SessionID(row.SessionID), Name: row.FromName},
			Text: row.Body, Truncated: row.Truncated != 0, State: row.State,
		}
		if row.ReceiverSessionID != "" {
			entry.To = &domain.SwarmFeedParty{SessionID: domain.SessionID(row.ReceiverSessionID), Name: row.ToName}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}
