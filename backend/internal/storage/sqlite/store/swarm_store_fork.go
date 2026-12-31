package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// recordSwarm writes a goal's swarm record in the transaction that writes the goal.
func recordSwarm(ctx context.Context, q *gen.Queries, session domain.SessionID, reviewID, retryOfTurnID string, msg domain.ConversationMessage, turnID string, now time.Time) error {
	if reviewID == "" && retryOfTurnID != "" {
		return reopenSwarms(ctx, q, session, retryOfTurnID)
	}
	if reviewID != "" || msg.SpawnOpeningPrompt || !strings.HasPrefix(msg.ClientMessageID, domain.GoalMessageIDPrefix) {
		return nil
	}
	person := domain.UserSentMessage(msg.Origin, msg.SenderSessionID, msg.AuthoredByUser)
	params := gen.InsertSwarmRequestParams{
		ID: "swarm-" + uuid.NewString(), ClientMessageID: msg.ClientMessageID, RecipientSessionID: session,
		AskedBySessionID: msg.SenderSessionID, AskedByName: msg.SenderDisplayName, Goal: domain.TypedText(msg.Text), TurnID: turnID, RequestedAt: now,
		AskedByAgent: !person,
	}
	// Where it was asked is a person's to say, never a session's or a token's.
	if person {
		params.StartedInSessionID = string(msg.StartedInSessionID)
		if msg.StartedFrom == domain.SwarmFromNewTask || msg.StartedFrom == domain.SwarmFromCommand {
			params.StartedFrom = msg.StartedFrom
		}
	}
	if err := q.InsertSwarmRequest(ctx, params); err != nil {
		return errors.Errorf("record swarm: %w", err)
	}
	return nil
}

// reopenSwarms follows a failed swarm again when work of its own is sent again:
// the goal's turn or a retry of it, or any turn of a worker it started.
func reopenSwarms(ctx context.Context, q *gen.Queries, session domain.SessionID, retryOfTurnID string) error {
	lineage, err := retryLineage(ctx, q, retryOfTurnID)
	if err != nil {
		return err
	}
	ids, err := jsonList(lineage)
	if err != nil {
		return err
	}
	if err := q.ReopenSwarmsForGoalRetry(ctx, ids); err != nil {
		return errors.Errorf("reopen the retried goal's swarm: %w", err)
	}
	// A record may not list the worker yet, so the turns that started it count.
	turns, err := q.SelectSwarmStartingTurns(ctx, string(session))
	if err != nil {
		return errors.Errorf("read the turns that started %s: %w", session, err)
	}
	var starting []string
	for _, turn := range turns {
		lineage, err := retryLineage(ctx, q, turn)
		if err != nil {
			return err
		}
		starting = append(starting, lineage...)
	}
	ids, err = jsonList(starting)
	if err != nil {
		return err
	}
	if err := q.ReopenSwarmsForWorkerRetry(ctx, gen.ReopenSwarmsForWorkerRetryParams{
		SessionID: string(session), StartingTurnIds: ids,
	}); err != nil {
		return errors.Errorf("reopen the swarms of retried worker %s: %w", session, err)
	}
	return nil
}

// retryLineage is turnID and the turns it is a retry of, newest first.
func retryLineage(ctx context.Context, q *gen.Queries, turnID string) ([]string, error) {
	var lineage []string
	for id := turnID; id != "" && len(lineage) < maxRetryLineageHops; {
		lineage = append(lineage, id)
		turn, err := q.SelectConversationTurnByID(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, errors.Errorf("read retried turn %s: %w", id, err)
		}
		id = turn.RetryOfTurnID.String
	}
	return lineage, nil
}

// ListSwarms returns the newest swarms that match filter, all of them when it
// has no limit.
func (s *Store) ListSwarms(ctx context.Context, filter domain.SwarmFilter) ([]domain.Swarm, error) {
	match := swarmMatch(filter)
	params := gen.ListSwarmRequestsParams{
		ID: match.ID, ProjectID: match.ProjectID, SessionID: match.SessionID, ClientMessageID: match.ClientMessageID,
		State: match.State, WorkerSessionID: match.WorkerSessionID, Query: match.Query, RowLimit: -1,
	}
	if filter.Limit > 0 {
		params.RowLimit = filter.Limit
	}
	if filter.After != nil {
		params.AfterAt, params.AfterID = filter.After.RequestedAt, nullString(filter.After.ID)
	}
	rows, err := s.qr.ListSwarmRequests(ctx, params)
	if err != nil {
		return nil, errors.Errorf("list swarms: %w", err)
	}
	return swarmsFromRows(rows)
}

// CountSwarms returns how many swarms match filter, whatever the page.
func (s *Store) CountSwarms(ctx context.Context, filter domain.SwarmFilter) (int64, error) {
	total, err := s.qr.CountSwarmRequests(ctx, swarmMatch(filter))
	if err != nil {
		return 0, errors.Errorf("count swarms: %w", err)
	}
	return total, nil
}

// swarmMatch is what a filter selects by; an empty field selects all.
func swarmMatch(filter domain.SwarmFilter) gen.CountSwarmRequestsParams {
	optional := func(value string) any {
		if value == "" {
			return nil
		}
		return value
	}
	return gen.CountSwarmRequestsParams{
		ID: optional(filter.ID), ProjectID: optional(string(filter.ProjectID)), SessionID: optional(string(filter.SessionID)),
		ClientMessageID: optional(filter.ClientMessageID), State: optional(string(filter.State)),
		WorkerSessionID: optional(string(filter.WorkerSessionID)), Query: optional(filter.Query),
	}
}

// ListUnsettledSwarms returns the swarms that are open or have a working worker.
func (s *Store) ListUnsettledSwarms(ctx context.Context) ([]domain.Swarm, error) {
	rows, err := s.qr.ListUnsettledSwarmRequests(ctx)
	if err != nil {
		return nil, errors.Errorf("list unsettled swarms: %w", err)
	}
	return swarmsFromRows(rows)
}

func swarmsFromRows(rows []gen.SwarmRequest) ([]domain.Swarm, error) {
	out := make([]domain.Swarm, 0, len(rows))
	for _, row := range rows {
		swarm := domain.Swarm{
			ID: row.ID, ProjectID: domain.ProjectID(row.ProjectID), ClientMessageID: row.ClientMessageID,
			RecipientSessionID: domain.SessionID(row.RecipientSessionID),
			SentToSessionID:    domain.SessionID(row.SentToSessionID),
			AskedBySessionID:   domain.SessionID(row.AskedBySessionID), AskedByName: row.AskedByName,
			AskedByAgent:       row.AskedByAgent,
			StartedInSessionID: domain.SessionID(row.StartedInSessionID), StartedInName: row.StartedInName,
			StartedFrom: row.StartedFrom,
			Goal:        domain.TypedText(row.Goal), TurnID: row.TurnID, RequestedAt: row.RequestedAt, EndedAt: nullTimePtr(row.EndedAt),
			State: domain.SwarmState(row.State), Reason: row.Reason, ReasonCode: domain.SwarmReasonCode(row.ReasonCode),
			StoppedBySessionID: domain.SessionID(row.StoppedBySessionID), Result: row.Result,
		}
		if err := json.Unmarshal([]byte(row.WorkersJson), &swarm.Workers); err != nil {
			return nil, errors.Errorf("read the workers of swarm %s: %w", row.ID, err)
		}
		if swarm.Workers == nil {
			swarm.Workers = []domain.SwarmWorker{}
		}
		out = append(out, swarm)
	}
	return out, nil
}

// SwarmRetryCount counts the turns these sessions were sent again.
func (s *Store) SwarmRetryCount(ctx context.Context, sessions []domain.SessionID) (int64, error) {
	ids, err := jsonList(sessions)
	if err != nil {
		return 0, err
	}
	count, err := s.qr.CountSwarmRetries(ctx, ids)
	if err != nil {
		return 0, errors.Errorf("count swarm retries: %w", err)
	}
	return count, nil
}

// SaveSwarmWorkers stores what was copied of a swarm's workers, in whatever
// state a retry has put the record since it was read. The copy has a deadline,
// so the wait for the writer ends with ctx.
func (s *Store) SaveSwarmWorkers(ctx context.Context, id string, workers []domain.SwarmWorker) error {
	encoded, err := encodeWorkers(id, workers)
	if err != nil {
		return err
	}
	if err := s.writeMu.LockContext(ctx); err != nil {
		return errors.Errorf("save the workers of swarm %s: %w", id, err)
	}
	defer s.writeMu.Unlock()
	if err := s.qw.UpdateSwarmWorkers(ctx, gen.UpdateSwarmWorkersParams{ID: id, WorkersJson: encoded}); err != nil {
		return errors.Errorf("save the workers of swarm %s: %w", id, err)
	}
	return nil
}

func encodeWorkers(id string, workers []domain.SwarmWorker) (string, error) {
	encoded, err := json.Marshal(workers)
	if err != nil {
		return "", errors.Errorf("encode the workers of swarm %s: %w", id, err)
	}
	return string(encoded), nil
}

// SaveSwarm stores what the watcher learned about a swarm. It saves nothing when
// one of sessions was sent a turn again since retries was counted, or the record
// is no longer in the state the reading began from: the reading predates that.
// It reports whether it saved.
func (s *Store) SaveSwarm(ctx context.Context, swarm domain.Swarm, was domain.SwarmState, sessions []domain.SessionID, retries int64) (bool, error) {
	ids, err := jsonList(sessions)
	if err != nil {
		return false, err
	}
	workers, err := encodeWorkers(swarm.ID, swarm.Workers)
	if err != nil {
		return false, err
	}
	var ended sql.NullTime
	if swarm.EndedAt != nil {
		ended = timeToNullTime(*swarm.EndedAt)
	}
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, errors.Errorf("save swarm %s: %w", swarm.ID, err)
	}
	defer s.writeMu.Unlock()
	now, err := s.qw.CountSwarmRetries(ctx, ids)
	if err != nil {
		return false, errors.Errorf("count swarm retries: %w", err)
	}
	if now != retries {
		return false, nil
	}
	saved, err := s.qw.UpdateSwarmRequest(ctx, gen.UpdateSwarmRequestParams{
		ID: swarm.ID, RecipientSessionID: string(swarm.RecipientSessionID), State: string(swarm.State), Reason: swarm.Reason,
		ReasonCode:         string(swarm.ReasonCode),
		StoppedBySessionID: string(swarm.StoppedBySessionID), Result: swarm.Result, WorkersJson: workers, EndedAt: ended,
		Was: string(was),
	})
	if err != nil {
		return false, errors.Errorf("save swarm %s: %w", swarm.ID, err)
	}
	return saved > 0, nil
}

// jsonList encodes ids for json_each. No ids must read as no rows, and "null" is
// one NULL row, which makes NOT IN match nothing.
func jsonList[T ~string](values []T) (string, error) {
	encoded, err := json.Marshal(append([]T{}, values...))
	if err != nil {
		return "", errors.Errorf("encode ids: %w", err)
	}
	return string(encoded), nil
}

// SwarmTurns returns the named turns that exist.
func (s *Store) SwarmTurns(ctx context.Context, turnIDs []string) (map[string]domain.SwarmTurn, error) {
	ids, err := jsonList(turnIDs)
	if err != nil {
		return nil, err
	}
	rows, err := s.qr.SelectSwarmTurns(ctx, ids)
	if err != nil {
		return nil, errors.Errorf("read swarm turns: %w", err)
	}
	out := make(map[string]domain.SwarmTurn, len(rows))
	for _, row := range rows {
		out[row.ID] = domain.SwarmTurn{
			SessionID: row.HandledBySessionID, State: row.State, RequestedAt: row.RequestedAt,
			StartedAt: nullTimePtr(row.StartedAt), CompletedAt: nullTimePtr(row.CompletedAt),
			StoppedAt: nullTimePtr(row.StoppedAt), StoppedBy: domain.SessionID(row.StoppedBySessionID),
			Steered: row.BatchDeliverySteerID != "",
		}
	}
	return out, nil
}

// SwarmOpenRequests returns each pending approval or question that no turn
// holds, with the turn that last started before it was asked, or "". A message
// another turn took along has a start too, but that turn is the one that asked.
// The times are compared here, as stored they are text.
func (s *Store) SwarmOpenRequests(ctx context.Context, conversationID string) ([]domain.OpenRequest, error) {
	asked, err := s.qr.SelectSwarmOpenRequests(ctx, conversationID)
	if err != nil {
		return nil, errors.Errorf("read the open requests of %s: %w", conversationID, err)
	}
	if len(asked) == 0 {
		return nil, nil
	}
	turns, err := s.qr.SelectSwarmTurnStarts(ctx, conversationID)
	if err != nil {
		return nil, errors.Errorf("read when the turns of %s started: %w", conversationID, err)
	}
	turns = slices.DeleteFunc(turns, func(turn gen.SelectSwarmTurnStartsRow) bool { return turn.PromotedToTurnID.Valid })
	open := make([]domain.OpenRequest, len(asked))
	for i, request := range asked {
		open[i].RequestID, open[i].AskedAt = request.RequestID, request.CreatedAt
		open[i].AskedIn = lastStarted(turns, request.CreatedAt)
	}
	return open, nil
}

// LastTurnStartedBy returns the conversation's turn that last started by at, or
// "". A turn rolled back since is not one.
func (s *Store) LastTurnStartedBy(ctx context.Context, conversationID string, at time.Time) (string, error) {
	turns, err := s.qr.SelectSwarmTurnStarts(ctx, conversationID)
	if err != nil {
		return "", errors.Errorf("read when the turns of %s started: %w", conversationID, err)
	}
	turns = slices.DeleteFunc(turns, func(turn gen.SelectSwarmTurnStartsRow) bool { return turn.RolledBackAt.Valid })
	return lastStarted(turns, at), nil
}

// SwarmNextWork is when a session first went on after that time, or zero: a turn
// started, or it was switched to a terminal, whose work has no turn. A switch asked
// for before that time counts from when it was done.
func (s *Store) SwarmNextWork(ctx context.Context, id domain.SessionID, conversationID string, after time.Time) (next time.Time, uncertain bool, err error) {
	turns, err := s.qr.SelectSwarmTurnStarts(ctx, conversationID)
	if err != nil {
		return time.Time{}, false, errors.Errorf("read when the turns of %s started: %w", conversationID, err)
	}
	switches, err := s.qr.SelectSwarmTerminalSwitches(ctx, id)
	if err != nil {
		return time.Time{}, false, errors.Errorf("read when %s was switched to a terminal: %w", id, err)
	}
	wentOn := func(at time.Time, interrupted bool) {
		if at.After(after) && (next.IsZero() || at.Before(next) || uncertain && at.Equal(next)) {
			next, uncertain = at, interrupted
		}
	}
	for _, turn := range turns {
		wentOn(turn.StartedAt.Time, false)
	}
	for _, toTerminal := range switches {
		interrupted := !toTerminal.Phase.Terminal() || toTerminal.Phase == domain.SessionInterfaceTransitionRecovery
		wentOn(toTerminal.CreatedAt, interrupted)
		wentOn(toTerminal.CompletedAt.Time, interrupted)
	}
	return next, uncertain, nil
}

// SwarmUsageBefore is what a session used before that time, for each model, with
// the counts a swarm's record keeps. unplaced reports usage left out because its
// time does not say whether it came before.
func (s *Store) SwarmUsageBefore(ctx context.Context, id domain.SessionID, before time.Time) (rows []domain.UsageModelAggregate, unplaced bool, err error) {
	moment := sql.NullTime{Time: before.UTC(), Valid: true}
	second := sql.NullTime{Time: before.UTC().Truncate(time.Second), Valid: true}
	used, err := s.qr.SelectSwarmUsageBefore(ctx, gen.SelectSwarmUsageBeforeParams{SessionID: id, Before: moment, BeforeSecond: second})
	if err != nil {
		return nil, false, errors.Errorf("read what %s used before %s: %w", id, before, err)
	}
	for _, row := range used {
		rows = append(rows, domain.UsageModelAggregate{
			Harness: row.Harness, ModelID: row.ModelID,
			Tokens: domain.UsageTokenMetrics{
				InputTokens:       int64PtrWhen(row.InputTokens, row.KnownInputCount == row.EventCount),
				CachedInputTokens: int64PtrWhen(row.CachedInputTokens, row.KnownCachedInputCount == row.EventCount),
				OutputTokens:      int64PtrWhen(row.OutputTokens, row.KnownOutputCount == row.EventCount),
			},
			Cost: domain.UsageCostAggregate{EventCount: row.EventCount, PricedEventCount: row.PricedEventCount, PricedTotalNanos: row.PricedTotalNanos},
		})
	}
	count, err := s.qr.CountSwarmUnplacedUsage(ctx, gen.CountSwarmUnplacedUsageParams{SessionID: id, Before: moment, BeforeSecond: second})
	if err != nil {
		return nil, false, errors.Errorf("count the usage of %s that may be from before %s: %w", id, before, err)
	}
	return rows, count > 0, nil
}

func lastStarted(turns []gen.SelectSwarmTurnStartsRow, at time.Time) string {
	id, last := "", time.Time{}
	for _, turn := range turns {
		if started := turn.StartedAt.Time; !started.After(at) && !started.Before(last) {
			id, last = turn.ID, started
		}
	}
	return id
}

// SwarmStopTargets returns the session's unfinished turns.
func (s *Store) SwarmStopTargets(ctx context.Context, session domain.SessionID, runningOnly bool) ([]string, error) {
	rows, err := s.qr.SelectSwarmStopTargets(ctx, session)
	if err != nil {
		return nil, errors.Errorf("read the turns a stop ends for %s: %w", session, err)
	}
	var out []string
	for _, row := range rows {
		if !runningOnly || row.State == domain.TurnStateRunning {
			out = append(out, row.ID)
		}
	}
	return out, nil
}

// MarkTurnsStopped records who pressed Stop; an empty by is a person. It
// returns the turns that carried no mark before.
func (s *Store) MarkTurnsStopped(ctx context.Context, turnIDs []string, by domain.SessionID, at time.Time) ([]string, error) {
	ids, err := jsonList(turnIDs)
	if err != nil {
		return nil, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	marked, err := s.qw.MarkSwarmTurnsStopped(ctx, gen.MarkSwarmTurnsStoppedParams{
		TurnIds: ids, StoppedAt: timeToNullTime(at), StoppedBySessionID: string(by),
	})
	if err != nil {
		return nil, errors.Errorf("mark turns stopped: %w", err)
	}
	return marked, nil
}

// UnmarkTurnsStopped takes back the marks of a press that did not work, from
// the turns that are still unfinished.
func (s *Store) UnmarkTurnsStopped(ctx context.Context, turnIDs []string) error {
	ids, err := jsonList(turnIDs)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.UnmarkSwarmTurnsStopped(ctx, ids); err != nil {
		return errors.Errorf("unmark turns: %w", err)
	}
	return nil
}

// SwarmLastAnswer returns the last assistant message of the named turns.
func (s *Store) SwarmLastAnswer(ctx context.Context, turnIDs []string) (string, error) {
	ids, err := jsonList(turnIDs)
	if err != nil {
		return "", err
	}
	text, err := s.qr.SelectSwarmLastAnswer(ctx, ids)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", errors.Errorf("read the last answer: %w", err)
	}
	return text, nil
}

// SwarmSendsFrom returns what sender put into the project's workers' chats since
// then, as a message or a steer, oldest first.
func (s *Store) SwarmSendsFrom(ctx context.Context, project domain.ProjectID, sender domain.SessionID, since time.Time) ([]domain.SwarmSend, error) {
	rows, err := s.qr.SelectSwarmSendsFrom(ctx, gen.SelectSwarmSendsFromParams{SenderSessionID: string(sender), Since: since})
	if err != nil {
		return nil, errors.Errorf("read messages from %s: %w", sender, err)
	}
	steers, err := s.qr.SelectSwarmSteersFrom(ctx, gen.SelectSwarmSteersFromParams{ProjectID: &project, SenderSessionID: string(sender), Since: since})
	if err != nil {
		return nil, errors.Errorf("read steers from %s: %w", sender, err)
	}
	out := make([]domain.SwarmSend, 0, len(rows)+len(steers))
	for _, row := range rows {
		out = append(out, domain.SwarmSend{SessionID: row.HandledBySessionID, Sender: sender, At: row.CreatedAt})
	}
	for _, row := range steers {
		out = append(out, domain.SwarmSend{SessionID: row.HandledBySessionID, Sender: sender, At: row.CreatedAt})
	}
	// Reused workers are listed in the order they were first sent work.
	slices.SortStableFunc(out, func(a, b domain.SwarmSend) int { return a.At.Compare(b.At) })
	return out, nil
}

// SwarmSendsTo returns every user message of a session's chat, the opening one
// marked, and every message another session steered into it.
func (s *Store) SwarmSendsTo(ctx context.Context, session domain.SessionID) ([]domain.SwarmSend, error) {
	rows, err := s.qr.SelectSwarmSendsTo(ctx, session)
	if err != nil {
		return nil, errors.Errorf("read messages to %s: %w", session, err)
	}
	steers, err := s.qr.SelectSwarmSteersTo(ctx, session)
	if err != nil {
		return nil, errors.Errorf("read steers to %s: %w", session, err)
	}
	out := make([]domain.SwarmSend, 0, len(rows)+len(steers))
	for i, row := range rows {
		out = append(out, domain.SwarmSend{SessionID: session, Sender: domain.SessionID(row.SenderSessionID), At: row.CreatedAt, Opening: i == 0})
	}
	for _, row := range steers {
		out = append(out, domain.SwarmSend{SessionID: session, Sender: domain.SessionID(row.SenderSessionID), At: row.CreatedAt})
	}
	return out, nil
}

// SwarmChildren returns the project's workers that parent started.
func (s *Store) SwarmChildren(ctx context.Context, project domain.ProjectID, parent domain.SessionID) ([]domain.SessionID, error) {
	ids, err := s.qr.SelectSwarmChildren(ctx, gen.SelectSwarmChildrenParams{ParentSessionID: string(parent), ProjectID: &project})
	if err != nil {
		return nil, errors.Errorf("read the workers %s started: %w", parent, err)
	}
	return ids, nil
}

// SwarmSubagentCount counts the subagent sessions a session started, only those from
// before that time when it is given.
func (s *Store) SwarmSubagentCount(ctx context.Context, session domain.SessionID, before time.Time) (count int64, err error) {
	starts, err := s.qr.SelectSwarmSubagentStarts(ctx, string(session))
	if err != nil {
		return 0, errors.Errorf("read when the subagents of %s started: %w", session, err)
	}
	for _, start := range starts {
		if before.IsZero() || start.Before(before) {
			count++
		}
	}
	return count, nil
}

// SwarmFingerprint changes when something a swarm is read from changes.
func (s *Store) SwarmFingerprint(ctx context.Context, project domain.ProjectID, sessions []domain.SessionID, since time.Time) (string, error) {
	ids, err := jsonList(sessions)
	if err != nil {
		return "", err
	}
	sessionFacts, err := s.qr.SelectSwarmSessionFacts(ctx, ids)
	if err != nil {
		return "", errors.Errorf("read swarm session facts: %w", err)
	}
	turnFacts, err := s.qr.SelectSwarmTurnFacts(ctx, gen.SelectSwarmTurnFactsParams{SessionIds: ids, Since: since})
	if err != nil {
		return "", errors.Errorf("read swarm turn facts: %w", err)
	}
	reportFacts, err := s.qr.SelectSwarmReportFacts(ctx, ids)
	if err != nil {
		return "", errors.Errorf("read swarm report facts: %w", err)
	}
	backlogFacts, err := s.qr.SelectSwarmBacklogFacts(ctx, gen.SelectSwarmBacklogFactsParams{ProjectID: project, Since: since})
	if err != nil {
		return "", errors.Errorf("read swarm backlog facts: %w", err)
	}
	childFacts, err := s.qr.SelectSwarmChildFacts(ctx, ids)
	if err != nil {
		return "", errors.Errorf("read swarm child facts: %w", err)
	}
	var out strings.Builder
	for _, facts := range [][]string{sessionFacts, turnFacts, reportFacts, backlogFacts, childFacts} {
		out.WriteString(strings.Join(facts, "\n"))
		out.WriteByte('\x00')
	}
	return out.String(), nil
}
