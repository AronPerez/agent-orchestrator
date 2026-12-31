// Package swarm keeps the record of each goal and the workers it started.
package swarm

import (
	"cmp"
	"context"
	"encoding/base64"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const (
	// sweepInterval is how long a new worker or a finished goal waits to be noticed.
	sweepInterval = 2 * time.Second
	// slowLook spaces the looks at an ended swarm with a worker still working,
	// and the retries of a reading that failed.
	slowLook = time.Minute
	// openReread bounds how long a change the fingerprint misses, such as a
	// message to a worker not listed yet, goes unread in an open swarm.
	openReread = time.Minute
	// rereadAfter is the same bound for an ended swarm or a failing reading.
	rereadAfter = 5 * time.Minute
	// endConfirm is how far apart two readings must both find a goal done:
	// between a background task's end and the turn it starts, nothing shows.
	endConfirm = domain.WakeGrace
	// endHoldLimit is the longest a session working without a turn keeps a done
	// goal open: nothing ages a chat session's "active". An open request has no
	// limit: a person may take hours to answer it.
	endHoldLimit = 30 * time.Minute
	// copyLimit is the longest a delete waits for the copy taken before it.
	copyLimit = 5 * time.Second

	taskDone   = "done"
	taskFailed = "failed"

	pageSize    = 50
	maxPageSize = 200
)

// ErrSessionGone is what a Reader returns for a session that no longer exists.
var ErrSessionGone = errors.New("the session no longer exists")

var errNewWorkers = errors.New("workers kept appearing while the goal was read")

var errCopied = errors.New("a worker was copied before its delete while the goal was read")

// Reader reads a goal or one of its workers as `ao task status` does.
type Reader interface {
	Goal(ctx context.Context, session domain.SessionID, turn string) (domain.TaskStatus, error)
	Worker(ctx context.Context, session domain.SessionID) (domain.TaskStatus, error)
}

// Store is the storage the record is kept in and copied from.
type Store interface {
	ListSwarms(ctx context.Context, filter domain.SwarmFilter) ([]domain.Swarm, error)
	CountSwarms(ctx context.Context, filter domain.SwarmFilter) (int64, error)
	ListUnsettledSwarms(ctx context.Context) ([]domain.Swarm, error)
	SaveSwarm(ctx context.Context, swarm domain.Swarm, was domain.SwarmState, sessions []domain.SessionID, retries int64) (bool, error)
	SaveSwarmWorkers(ctx context.Context, id string, workers []domain.SwarmWorker) error
	SwarmRetryCount(ctx context.Context, sessions []domain.SessionID) (int64, error)
	SwarmChildren(ctx context.Context, project domain.ProjectID, parent domain.SessionID) ([]domain.SessionID, error)
	SwarmTurns(ctx context.Context, turnIDs []string) (map[string]domain.SwarmTurn, error)
	SwarmStopTargets(ctx context.Context, session domain.SessionID, runningOnly bool) ([]string, error)
	MarkTurnsStopped(ctx context.Context, turnIDs []string, by domain.SessionID, at time.Time) ([]string, error)
	UnmarkTurnsStopped(ctx context.Context, turnIDs []string) error
	SwarmLastAnswer(ctx context.Context, turnIDs []string) (string, error)
	SwarmSendsFrom(ctx context.Context, project domain.ProjectID, sender domain.SessionID, since time.Time) ([]domain.SwarmSend, error)
	SwarmSendsTo(ctx context.Context, session domain.SessionID) ([]domain.SwarmSend, error)
	SwarmSubagentCount(ctx context.Context, session domain.SessionID, before time.Time) (int64, error)
	SwarmFingerprint(ctx context.Context, project domain.ProjectID, sessions []domain.SessionID, since time.Time) (string, error)
	GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error)
	ConversationForSession(ctx context.Context, session domain.SessionID) (domain.ConversationRecord, error)
	SwarmOpenRequests(ctx context.Context, conversationID string) ([]domain.OpenRequest, error)
	ListSessionArtifacts(ctx context.Context, id domain.SessionID) ([]domain.SessionArtifactRecord, error)
	ListPRsBySession(ctx context.Context, id domain.SessionID) ([]domain.PullRequest, error)
	ListUsageModelAggregates(ctx context.Context, id domain.SessionID) ([]domain.UsageModelAggregate, error)
	SwarmUsageBefore(ctx context.Context, id domain.SessionID, before time.Time) (rows []domain.UsageModelAggregate, unplaced bool, err error)
	SwarmNextWork(ctx context.Context, id domain.SessionID, conversationID string, after time.Time) (next time.Time, uncertain bool, err error)
	ListBacklogTasks(ctx context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error)
	SwarmGoalLineage(ctx context.Context, turnID string) ([]string, error)
	SwarmFeedRows(ctx context.Context, query domain.SwarmFeedQuery) ([]domain.SwarmFeedEntry, error)
	GetProject(ctx context.Context, id string) (domain.ProjectRecord, bool, error)
}

// Deps wires a Service.
type Deps struct {
	Store  Store
	Reader Reader
	Now    func() time.Time
	Log    *slog.Logger
	// Attaching reports a chat this daemon has neither attached to again nor
	// given up on since it started. Nil when there is nothing to attach.
	Attaching func(domain.SessionRecord) bool
	// CanAnswer reports whether a session's chat can still take an answer to a
	// request it shows as pending. Nil takes every one as answerable.
	CanAnswer func(domain.SessionID, string) bool
	// Notify raises the bell's notice of a person's swarm that has ended. Nil
	// raises none.
	Notify func(context.Context, ports.NotificationIntent) error
}

// Service is the only writer of how a swarm ends.
type Service struct {
	store     Store
	reader    Reader
	now       func() time.Time
	log       *slog.Logger
	attaching func(domain.SessionRecord) bool
	canAnswer func(domain.SessionID, string) bool
	notify    func(context.Context, ports.NotificationIntent) error
	// seen is touched by Sweep alone.
	seen map[string]readMark
	// writing holds one token: whoever writes a record holds it. It is a
	// channel so that a delete can stop waiting. copies counts the workers
	// copied before a delete and the late counts saved: a reading listed before
	// one is not saved.
	writing   chan struct{}
	copies    atomic.Int64
	copyLimit time.Duration
	// pressMu makes a press's marks and their count one step. pressed counts,
	// by turn, the presses that rely on the mark a press made.
	pressMu sync.Mutex
	pressed map[string]int
}

type readMark struct {
	facts string
	// at is the last reading, looked the last time the swarm was looked at.
	at, looked time.Time
	holding
	// attaching is set while a chat of an open swarm is not attached to again.
	attaching bool
	// failed is the last reading's error, so the same one is reported once.
	failed string
}

// holding is what the readings of an open swarm carry to the next one. A reading
// that does not find it done drops the two times that say how long it has.
type holding struct {
	// doneSince is when they began to find it done, and limits how long it is
	// held. quietSince is when they began to find no chat at work either.
	doneSince, quietSince time.Time
	// workedAt is the last reading that found a chat at work with no turn, or
	// waiting for an answer.
	workedAt time.Time
}

// New builds a Service.
func New(deps Deps) *Service {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	if deps.Attaching == nil {
		deps.Attaching = func(domain.SessionRecord) bool { return false }
	}
	if deps.CanAnswer == nil {
		deps.CanAnswer = func(domain.SessionID, string) bool { return true }
	}
	return &Service{
		store: deps.Store, reader: deps.Reader, now: deps.Now, log: deps.Log, attaching: deps.Attaching, canAnswer: deps.CanAnswer, notify: deps.Notify,
		seen: map[string]readMark{}, pressed: map[string]int{}, writing: make(chan struct{}, 1), copyLimit: copyLimit,
	}
}

// List returns a page of the recorded swarms, newest first. A calling session
// reads only its own project's.
func (s *Service) List(ctx context.Context, caller domain.SessionID, filter domain.SwarmFilter, cursor string) (domain.SwarmPage, error) {
	page := domain.SwarmPage{Swarms: []domain.Swarm{}}
	if cursor != "" {
		after, err := decodeCursor(cursor)
		if err != nil {
			return page, err
		}
		filter.After = &after
	}
	if caller != "" {
		rec, found, err := s.store.GetSession(ctx, caller)
		if err != nil || !found {
			return page, err
		}
		filter.ProjectID = rec.ProjectID
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = pageSize
	}
	limit = min(limit, maxPageSize)
	filter.Limit = limit + 1 // one more shows whether another page follows
	swarms, err := s.store.ListSwarms(ctx, filter)
	if err != nil {
		return page, err
	}
	if page.Total, err = s.store.CountSwarms(ctx, filter); err != nil {
		return page, err
	}
	if int64(len(swarms)) > limit {
		swarms = swarms[:limit]
		page.NextCursor = encodeCursor(swarms[limit-1].RequestedAt, swarms[limit-1].ID)
	}
	page.Swarms = swarms
	return page, nil
}

// Get returns one swarm the caller may read; any other is not found.
func (s *Service) Get(ctx context.Context, caller domain.SessionID, project domain.ProjectID, id string) (domain.Swarm, error) {
	page, err := s.List(ctx, caller, domain.SwarmFilter{ID: id, ProjectID: project}, "")
	if err != nil {
		return domain.Swarm{}, err
	}
	if len(page.Swarms) == 0 {
		return domain.Swarm{}, apierr.NotFound("SWARM_NOT_FOUND", "Unknown swarm")
	}
	swarm, err := s.withLateUsage(page.Swarms[0])
	if err != nil {
		s.log.Warn("swarm shown with the usage saved so far", "swarm", swarm.ID, "error", err)
	}
	return swarm, nil
}

// withLateUsage gives a swarm the usage recorded since it was saved. It is saved
// before it is shown: the sessions it was counted from can be deleted, and a count
// must not go down again. As in CopyBeforeDelete, no caller limits the reading.
func (s *Service) withLateUsage(saved domain.Swarm) (domain.Swarm, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.copyLimit)
	defer cancel()
	found := saved
	found.Workers = slices.Clone(saved.Workers)
	if gained, err := s.recount(ctx, &found, ""); !gained {
		return saved, err
	}
	release, err := s.holdWriting(ctx)
	if err != nil {
		return saved, err
	}
	defer release()
	// Read again: a sweep can have saved the record since.
	latest, err := s.store.ListSwarms(ctx, domain.SwarmFilter{ID: saved.ID})
	if err != nil || len(latest) == 0 {
		return saved, err
	}
	gained, recountErr := s.recount(ctx, &latest[0], "")
	if gained {
		if err := s.store.SaveSwarmWorkers(ctx, saved.ID, latest[0].Workers); err != nil {
			return saved, err
		}
		s.copies.Add(1)
	}
	return latest[0], recountErr
}

// holdWriting takes the token whoever writes a record holds, unless ctx ends first.
func (s *Service) holdWriting(ctx context.Context) (release func(), err error) {
	select {
	case s.writing <- struct{}{}:
		return func() { <-s.writing }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// encodeCursor names a place in a newest-first list.
func encodeCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "\n" + id))
}

func decodeCursor(raw string) (domain.SwarmPosition, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	at, id, _ := strings.Cut(string(decoded), "\n")
	requested, timeErr := time.Parse(time.RFC3339Nano, at)
	if err != nil || timeErr != nil || id == "" {
		return domain.SwarmPosition{}, apierr.Invalid("INVALID_SWARM_CURSOR", "Swarm cursor is invalid", nil)
	}
	return domain.SwarmPosition{RequestedAt: requested.UTC(), ID: id}, nil
}

// Run sweeps at once and then every sweepInterval until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("swarm records not updated", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sweep updates every unsettled swarm something has happened to.
func (s *Service) Sweep(ctx context.Context) error {
	copies := s.copies.Load() // before the records are listed
	swarms, err := s.store.ListUnsettledSwarms(ctx)
	if err != nil {
		return err
	}
	var failures []error
	seen := make(map[string]readMark, len(swarms))
	for _, swarm := range swarms {
		mark, err := s.update(ctx, swarm, copies)
		if err != nil {
			failures = append(failures, errors.Errorf("swarm %s: %w", swarm.ID, err))
		}
		seen[swarm.ID] = mark
	}
	s.seen = seen
	return errors.Join(failures...)
}

func (s *Service) update(ctx context.Context, swarm domain.Swarm, copies int64) (readMark, error) {
	now := s.now()
	open := swarm.State == domain.SwarmOpen
	last, known := s.seen[swarm.ID]
	if known && (!open || last.failed != "") && now.Sub(last.looked) < slowLook {
		return last, nil
	}
	sessions := []domain.SessionID{swarm.RecipientSessionID}
	for _, worker := range swarm.Workers {
		if !worker.Reused && worker.SessionID != "" {
			sessions = append(sessions, worker.SessionID)
		}
	}
	facts, attaching, err := s.look(ctx, swarm, sessions)
	if err != nil {
		return readMark{looked: now, holding: last.holding, failed: err.Error()}, err
	}
	reread := rereadAfter
	if open && last.failed == "" {
		reread = openReread
	}
	// The second of the two readings that end a swarm is due whatever changed.
	confirm := !last.quietSince.IsZero() && last.at.Sub(last.quietSince) < endConfirm && now.Sub(last.quietSince) >= endConfirm
	// Attaching changes no stored fact, and it is what lets a done goal end.
	attached := last.attaching && !attaching
	if known && !confirm && !attached && last.facts == facts && now.Sub(last.at) < reread {
		last.looked, last.attaching = now, attaching
		return last, nil
	}
	mark := readMark{facts: facts, at: now, looked: now, attaching: attaching}
	mark.holding, err = s.readAndSave(ctx, swarm, sessions, last.holding, attaching, copies)
	// Nothing was saved. No facts, so the next sweep reads it again.
	if errors.Is(err, errNewWorkers) {
		return readMark{holding: holding{workedAt: last.workedAt}}, nil
	}
	if errors.Is(err, errCopied) {
		return readMark{holding: last.holding}, nil
	}
	if err != nil {
		mark.failed, mark.holding = err.Error(), last.holding
		if mark.failed == last.failed {
			err = nil
		}
	}
	return mark, err
}

// look reads the cheap facts that say whether a swarm is due to be read again.
func (s *Service) look(ctx context.Context, swarm domain.Swarm, sessions []domain.SessionID) (facts string, attaching bool, err error) {
	facts, err = s.store.SwarmFingerprint(ctx, swarm.ProjectID, sessions, swarm.RequestedAt)
	if err == nil && swarm.State == domain.SwarmOpen {
		attaching, err = s.anyAttaching(ctx, sessions)
	}
	return facts, attaching, err
}

// readAndSave saves a reading unless a retry or a copy taken before a delete may
// have overtaken it. A holder or worker the reading itself found has not had its
// retries counted, so it is read again. held and attaching are passed to read,
// and its answer returned.
func (s *Service) readAndSave(ctx context.Context, swarm domain.Swarm, sessions []domain.SessionID, held holding, attaching bool, copies int64) (holding, error) {
	for range 2 {
		retries, err := s.store.SwarmRetryCount(ctx, sessions)
		if err != nil {
			return holding{}, err
		}
		reading := swarm
		reading.Workers = slices.Clone(swarm.Workers)
		next, err := s.read(ctx, &reading, held, attaching)
		if err != nil {
			return holding{}, err
		}
		found := []domain.SessionID{reading.RecipientSessionID}
		for _, worker := range reading.Workers {
			if !worker.Reused && worker.SessionID != "" {
				found = append(found, worker.SessionID)
			}
		}
		counted := len(sessions)
		for _, id := range found {
			if !slices.Contains(sessions, id) {
				sessions = append(sessions, id)
			}
		}
		if len(sessions) == counted {
			saved, err := s.save(ctx, reading, swarm.State, sessions, retries, copies)
			// Only the write that takes a swarm out of open says it ended, so
			// one that ended before, or a later read of it, says nothing.
			if saved && swarm.State == domain.SwarmOpen && reading.State != domain.SwarmOpen {
				s.announce(ctx, reading)
			}
			return next, err
		}
	}
	return holding{}, errNewWorkers
}

// save stores a reading unless a worker was copied since its records were
// listed, and reports whether the record took it.
func (s *Service) save(ctx context.Context, reading domain.Swarm, was domain.SwarmState, sessions []domain.SessionID, retries, copies int64) (bool, error) {
	s.writing <- struct{}{}
	defer func() { <-s.writing }()
	if s.copies.Load() != copies {
		return false, errCopied
	}
	return s.store.SaveSwarm(ctx, reading, was, sessions, retries)
}

// goalRead is one reading of a goal, shared by the steps that record it.
type goalRead struct {
	status  domain.TaskStatus
	gone    bool
	turnIDs []string
	turns   map[string]domain.SwarmTurn
	holder  domain.SessionID
	// takenAt is when a running turn took the goal in, as "send now" does, and
	// zero otherwise. What happened before is not this goal's.
	takenAt time.Time
}

// during reports whether at falls inside one of the goal's turns.
func (g goalRead) during(at, now time.Time) bool {
	if at.Before(g.takenAt) {
		return false
	}
	for _, turn := range g.turns {
		if turn.StartedAt == nil {
			continue
		}
		end := now
		if turn.CompletedAt != nil {
			end = *turn.CompletedAt
		}
		if !at.Before(*turn.StartedAt) && !at.After(end) {
			return true
		}
	}
	return false
}

func (s *Service) readGoal(ctx context.Context, swarm domain.Swarm) (goalRead, error) {
	goal := goalRead{holder: swarm.RecipientSessionID, turnIDs: []string{swarm.TurnID}}
	status, err := s.reader.Goal(ctx, swarm.RecipientSessionID, swarm.TurnID)
	switch {
	case errors.Is(err, ErrSessionGone):
		goal.gone = true
	case err != nil:
		return goal, errors.Errorf("read the goal: %w", err)
	default:
		goal.status = status
		for _, id := range append(status.Turns, status.TurnID) {
			goal.turnIDs = appendNew(goal.turnIDs, id)
		}
		if len(status.SessionIDs) > 0 {
			goal.holder = domain.SessionID(status.SessionIDs[0])
		}
	}
	goal.turns, err = s.store.SwarmTurns(ctx, goal.turnIDs)
	// Only a turn taken into another completes without ever starting. One taken in
	// with a batch is given a start.
	if asked := goal.turns[swarm.TurnID]; asked.State == domain.TurnStateCompleted && (asked.StartedAt == nil || asked.Steered) && asked.CompletedAt != nil {
		goal.takenAt = *asked.CompletedAt
	}
	return goal, err
}

// read records one reading. held is what the earlier readings of an open swarm
// found, and it returns the same for the next one. attaching is taken before the
// reading, so one made while a chat was still unattached never counts.
func (s *Service) read(ctx context.Context, swarm *domain.Swarm, held holding, attaching bool) (holding, error) {
	goal, err := s.readGoal(ctx, *swarm)
	if err != nil {
		return holding{}, err
	}
	open := swarm.State == domain.SwarmOpen
	if open {
		swarm.RecipientSessionID = goal.holder
	}
	if err := s.addWorkers(ctx, swarm, goal); err != nil {
		return holding{}, err
	}
	added, err := s.addChildren(ctx, swarm)
	if err != nil {
		return holding{}, err
	}
	finished, err := s.readWorkers(ctx, swarm, goal, open)
	if err != nil {
		return holding{}, err
	}
	answer, err := s.store.SwarmLastAnswer(ctx, goal.turnIDs)
	if err != nil {
		return holding{}, err
	}
	swarm.Result = cmp.Or(answer, swarm.Result)
	if !open {
		return holding{}, nil
	}
	return s.endOpen(ctx, swarm, goal, finished, added, held, attaching)
}

// endOpen ends an open swarm once the reading says its goal is over and nothing
// holds it.
func (s *Service) endOpen(ctx context.Context, swarm *domain.Swarm, goal goalRead, finished time.Time,
	added map[domain.SessionID]time.Time, held holding, attaching bool,
) (holding, error) {
	next := holding{workedAt: held.workedAt}
	s.settle(swarm, goal, finished)
	// The open swarm's feed showed what was said while a chat worked past its
	// turns, so a swarm whose stored finishes are older than that work ends now.
	// A later turn finishes after it.
	if swarm.State == domain.SwarmDone && swarm.EndedAt.Before(held.workedAt) {
		now := s.now()
		swarm.EndedAt = &now
	}
	ended := swarm.EndedAt
	if swarm.State == domain.SwarmDone {
		seen, hold, goesOn, err := s.holdDone(ctx, goal, held, attaching)
		if err != nil {
			return held, err
		}
		if hold {
			next = seen
			swarm.State, swarm.EndedAt = domain.SwarmOpen, nil
		}
		if goesOn {
			ended = nil // so a worker started now is the goal's own
		}
	}
	// One started after the goal ended, but before this reading, is not part of it.
	if ended != nil {
		swarm.Workers = slices.DeleteFunc(swarm.Workers, func(worker domain.SwarmWorker) bool {
			created, isNew := added[worker.SessionID]
			return isNew && created.After(*ended)
		})
	}
	return next, nil
}

// holdDone says whether a goal read done stays open for now, and whether its
// work may still go on. It returns what to carry to the next reading, with no
// times for a reading that does not count.
func (s *Service) holdDone(ctx context.Context, goal goalRead, held holding, attaching bool) (next holding, hold, goesOn bool, err error) {
	waitedFor := asSessionIDs(goal.status.SessionIDs)
	if !attaching {
		// The reading may have found a worker that was not watched yet.
		if attaching, err = s.anyAttaching(ctx, waitedFor); err != nil {
			return next, false, false, err
		}
	}
	next.workedAt = held.workedAt
	if attaching {
		return next, true, true, nil
	}
	now := s.now()
	asking, err := s.anyChat(ctx, waitedFor, func(rec domain.SessionRecord) (bool, error) {
		return s.asksForGoal(ctx, rec, goal)
	})
	if err != nil {
		return next, false, false, err
	}
	if asking {
		// No doneSince: what the answer leads to gets the whole endHoldLimit.
		next.workedAt = now
		return next, true, true, nil
	}
	if next.doneSince = held.doneSince; next.doneSince.IsZero() {
		next.doneSince = now
	}
	if now.Sub(next.doneSince) >= endHoldLimit {
		return next, false, false, nil
	}
	goesOn, err = s.anyChat(ctx, waitedFor, func(rec domain.SessionRecord) (bool, error) {
		return s.worksWithoutTurn(ctx, rec)
	})
	if goesOn {
		next.workedAt = now
	}
	if err != nil || goesOn {
		return next, true, goesOn, err
	}
	if next.quietSince = held.quietSince; next.quietSince.IsZero() {
		next.quietSince = now
	}
	return next, now.Sub(next.quietSince) < endConfirm, false, nil
}

// TurnlessWork is what no turn shows of these sessions, read once for a command
// that keeps no earlier readings: the approvals and questions they have open,
// and whether one is still at work, which is a chat not attached to again yet or
// one at work with no turn for less than endHoldLimit.
func (s *Service) TurnlessWork(ctx context.Context, sessionIDs []string) (domain.TurnlessWork, error) {
	ids := asSessionIDs(sessionIDs)
	var work domain.TurnlessWork
	_, err := s.anyChat(ctx, ids, func(rec domain.SessionRecord) (bool, error) {
		open, err := s.openRequests(ctx, rec)
		work.Waiting = append(work.Waiting, open...)
		return false, err
	})
	if err != nil {
		return work, err
	}
	work.Working, err = s.anyAttaching(ctx, ids)
	if err != nil || work.Working {
		return work, err
	}
	work.Working, err = s.anyChat(ctx, ids, func(rec domain.SessionRecord) (bool, error) {
		// Only a change of state moves this time, so it says since when.
		if s.now().Sub(rec.Activity.LastActivityAt) >= endHoldLimit {
			return false, nil
		}
		return s.worksWithoutTurn(ctx, rec)
	})
	return work, err
}

// asSessionIDs types the session ids a task status lists.
func asSessionIDs(raw []string) []domain.SessionID {
	ids := make([]domain.SessionID, len(raw))
	for i, id := range raw {
		ids[i] = domain.SessionID(id)
	}
	return ids
}

// anyAttaching reports a chat among these sessions that is not attached to
// again yet. A sleeping one never is, so it is not waited for.
func (s *Service) anyAttaching(ctx context.Context, ids []domain.SessionID) (bool, error) {
	return s.anyChat(ctx, ids, func(rec domain.SessionRecord) (bool, error) {
		return s.reattaching(rec), nil
	})
}

func (s *Service) reattaching(rec domain.SessionRecord) bool {
	return rec.HibernatedAt == nil && s.attaching(rec)
}

// openRequests lists the approvals and questions a chat has open that no turn
// holds and that can still be answered. A turn running meanwhile does not hide
// one: it may be other work. A decision card is not one.
func (s *Service) openRequests(ctx context.Context, rec domain.SessionRecord) ([]domain.OpenRequest, error) {
	// What a dead agent asked, or a chat not attached to again, cannot be answered.
	if rec.Activity.State == domain.ActivityExited || s.reattaching(rec) {
		return nil, nil
	}
	conversation, err := s.store.ConversationForSession(ctx, rec.ID)
	if errors.Is(err, domain.ErrNoConversation) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	open, err := s.store.SwarmOpenRequests(ctx, conversation.ID)
	open = slices.DeleteFunc(open, func(request domain.OpenRequest) bool {
		return !s.canAnswer(rec.ID, request.RequestID)
	})
	for i := range open {
		open[i].Session = string(rec.ID)
	}
	return open, err
}

// asksForGoal reports a chat with a request open that the goal waits for. The
// goal's own chat also takes other work, whose requests are not the goal's, and
// neither are those from before a running turn took the goal in.
func (s *Service) asksForGoal(ctx context.Context, rec domain.SessionRecord, goal goalRead) (bool, error) {
	open, err := s.openRequests(ctx, rec)
	return slices.ContainsFunc(open, func(request domain.OpenRequest) bool {
		return rec.ID != goal.holder || slices.Contains(goal.turnIDs, request.AskedIn) && !request.AskedAt.Before(goal.takenAt)
	}), err
}

// worksWithoutTurn reports a chat at work with no turn queued or running, as an
// agent woken by its own background task is. The status reading sees only turns.
func (s *Service) worksWithoutTurn(ctx context.Context, rec domain.SessionRecord) (bool, error) {
	if rec.Activity.State != domain.ActivityActive && rec.Activity.State != domain.ActivityBlocked {
		return false, nil
	}
	turns, err := s.store.SwarmStopTargets(ctx, rec.ID, false)
	return err == nil && len(turns) == 0, err
}

// anyChat reports whether is holds for one of these sessions that is a chat not
// yet ended.
func (s *Service) anyChat(ctx context.Context, ids []domain.SessionID, is func(domain.SessionRecord) (bool, error)) (bool, error) {
	for _, id := range ids {
		rec, found, err := s.store.GetSession(ctx, id)
		if err != nil {
			return false, err
		}
		if !found || rec.IsTerminated || domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat {
			continue
		}
		if yes, err := is(rec); err != nil || yes {
			return yes, err
		}
	}
	return false, nil
}

// addWorkers adds the workers the goal started, refused starts and reused ones.
func (s *Service) addWorkers(ctx context.Context, swarm *domain.Swarm, goal goalRead) error {
	addStarted(swarm, goal.status.SessionIDs)
	if err := s.addRefused(ctx, swarm, goal); err != nil {
		return err
	}
	if goal.gone {
		return nil
	}
	return s.addReused(ctx, swarm, goal)
}

// workerAt is the index of a session's entry, or -1.
func workerAt(swarm *domain.Swarm, id domain.SessionID) int {
	return slices.IndexFunc(swarm.Workers, func(worker domain.SwarmWorker) bool { return worker.SessionID == id })
}

// addStarted adds the sessions the reading lists after the one holding the goal.
func addStarted(swarm *domain.Swarm, sessionIDs []string) {
	for i, raw := range sessionIDs {
		if i == 0 {
			continue
		}
		id := domain.SessionID(raw)
		switch at := workerAt(swarm, id); {
		case at < 0:
			swarm.Workers = append(swarm.Workers, domain.SwarmWorker{SessionID: id, Name: raw})
		case swarm.Workers[at].Reused:
			swarm.Workers[at] = domain.SwarmWorker{SessionID: id, Name: swarm.Workers[at].Name}
		}
	}
}

// addRefused adds the starts that failed before any session existed.
func (s *Service) addRefused(ctx context.Context, swarm *domain.Swarm, goal goalRead) error {
	tasks, err := s.store.ListBacklogTasks(ctx, domain.BacklogFilter{OriginTurnIDs: goal.turnIDs, IncludeHistory: true})
	if err != nil {
		return err
	}
	for _, task := range tasks {
		failed := task.Status == domain.BacklogFailed || task.Status == domain.BacklogExpired
		known := slices.ContainsFunc(swarm.Workers, func(worker domain.SwarmWorker) bool { return worker.BacklogTaskID == task.ID })
		if failed && task.SessionID == nil && !known && !task.CreatedAt.Before(goal.takenAt) {
			swarm.Workers = append(swarm.Workers, domain.SwarmWorker{
				BacklogTaskID: task.ID, Name: task.Name, Agent: string(task.Harness),
				State: domain.SwarmWorkerFailed, Reason: task.ErrorMessage, ReasonCode: domain.SwarmReasonNeverStarted,
			})
		}
	}
	return nil
}

// addReused adds the sessions that existed before the goal and were sent work during it.
func (s *Service) addReused(ctx context.Context, swarm *domain.Swarm, goal goalRead) error {
	sends, err := s.store.SwarmSendsFrom(ctx, swarm.ProjectID, goal.holder, swarm.RequestedAt)
	if err != nil {
		return err
	}
	now := s.now()
	for _, send := range sends {
		id := send.SessionID
		if id == swarm.AskedBySessionID || id == swarm.StartedInSessionID || workerAt(swarm, id) >= 0 || !goal.during(send.At, now) {
			continue
		}
		rec, found, err := s.store.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if found && rec.ProjectID == swarm.ProjectID && rec.CreatedAt.Before(swarm.RequestedAt) {
			swarm.Workers = append(swarm.Workers, domain.SwarmWorker{
				SessionID: id, Name: cmp.Or(rec.DisplayName, string(id)), Agent: string(rec.Harness), Reused: true,
			})
		}
	}
	return nil
}

// addChildren adds the workers the swarm's own workers started, and theirs,
// from when the goal was sent until the swarm ended. It returns when each one
// added now was created.
func (s *Service) addChildren(ctx context.Context, swarm *domain.Swarm) (map[domain.SessionID]time.Time, error) {
	added := map[domain.SessionID]time.Time{}
	// The list grows as it is walked, which follows a child's own workers too.
	for i := 0; i < len(swarm.Workers); i++ {
		parent := swarm.Workers[i]
		if parent.Reused || parent.SessionID == "" {
			continue
		}
		ids, err := s.store.SwarmChildren(ctx, swarm.ProjectID, parent.SessionID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if workerAt(swarm, id) >= 0 {
				continue
			}
			rec, found, err := s.store.GetSession(ctx, id)
			if err != nil {
				return nil, err
			}
			if !found || !rec.CreatedAt.After(swarm.RequestedAt) || swarm.EndedAt != nil && rec.CreatedAt.After(*swarm.EndedAt) {
				continue
			}
			swarm.Workers = append(swarm.Workers, domain.SwarmWorker{SessionID: id, Name: string(id), StartedBySessionID: parent.SessionID})
			added[id] = rec.CreatedAt
		}
	}
	return added, nil
}

// startedMembers are the workers the goal started, whose messages to each other
// are this goal's. The holder's count only while the goal runs.
func startedMembers(workers []domain.SwarmWorker, holder domain.SessionID) map[domain.SessionID]bool {
	members := map[domain.SessionID]bool{}
	for _, worker := range workers {
		if !worker.Reused {
			members[worker.SessionID] = true
		}
	}
	delete(members, holder)
	return members
}

// readWorkers updates each started worker and returns when the finished ones stopped working.
func (s *Service) readWorkers(ctx context.Context, swarm *domain.Swarm, goal goalRead, open bool) (time.Time, error) {
	var finished time.Time
	members := startedMembers(swarm.Workers, goal.holder)
	for i := range swarm.Workers {
		worker := &swarm.Workers[i]
		if !stillRead(*worker, open) {
			continue
		}
		turn, err := s.readWorker(ctx, worker)
		if err != nil {
			return finished, err
		}
		// A worker's own worker does not move when the goal ended.
		if worker.StartedBySessionID == "" && worker.State != domain.SwarmWorkerWorking && turn.CompletedAt != nil && turn.CompletedAt.After(finished) {
			finished = *turn.CompletedAt
		}
		if err := s.copyWorker(ctx, worker, goal, members); err != nil {
			return finished, err
		}
	}
	return finished, nil
}

// stillRead reports a worker a reading of its record looks at. An ended swarm
// still reads a worker that joined late and has no state yet.
func stillRead(worker domain.SwarmWorker, open bool) bool {
	if worker.Reused || worker.SessionID == "" {
		return false
	}
	return open || worker.State == "" || worker.State == domain.SwarmWorkerWorking
}

func (s *Service) readWorker(ctx context.Context, worker *domain.SwarmWorker) (domain.SwarmTurn, error) {
	status, err := s.reader.Worker(ctx, worker.SessionID)
	if errors.Is(err, ErrSessionGone) {
		if worker.State == "" || worker.State == domain.SwarmWorkerWorking {
			worker.State, worker.Reason, worker.ReasonCode = domain.SwarmWorkerFailed, "", domain.SwarmReasonSessionDeleted
		}
		return domain.SwarmTurn{}, nil
	}
	if err != nil {
		return domain.SwarmTurn{}, errors.Errorf("read worker %s: %w", worker.SessionID, err)
	}
	turns, err := s.store.SwarmTurns(ctx, []string{status.TurnID})
	if err != nil {
		return domain.SwarmTurn{}, err
	}
	turn := turns[status.TurnID]
	worker.ReasonCode = ""
	switch status.Status {
	case taskDone:
		worker.State, worker.Reason = domain.SwarmWorkerFinished, ""
	case taskFailed:
		worker.State, worker.Reason = domain.SwarmWorkerFailed, status.Reason
		if turn.StoppedAt != nil {
			worker.State, worker.Reason = domain.SwarmWorkerStopped, ""
		}
	default:
		worker.State, worker.Reason = domain.SwarmWorkerWorking, ""
	}
	worker.EndedAt = nil
	if worker.State != domain.SwarmWorkerWorking {
		worker.EndedAt = turn.CompletedAt
	}
	return turn, nil
}

// copyWorker copies what must outlive the worker's session. A list is never emptied by a later read.
func (s *Service) copyWorker(ctx context.Context, worker *domain.SwarmWorker, goal goalRead, members map[domain.SessionID]bool) error {
	rec, found, err := s.store.GetSession(ctx, worker.SessionID)
	if err != nil || !found {
		return err
	}
	worker.Name = cmp.Or(rec.DisplayName, string(rec.ID))
	worker.Agent = string(rec.Harness)
	worker.StartedAt = &rec.CreatedAt
	artifacts, err := s.store.ListSessionArtifacts(ctx, rec.ID)
	if err != nil {
		return err
	}
	for _, artifact := range artifacts {
		if artifact.RegisteredAt != nil {
			worker.Files = appendNew(worker.Files, artifact.Path)
		}
	}
	prs, err := s.store.ListPRsBySession(ctx, rec.ID)
	if err != nil {
		return err
	}
	for _, pr := range prs {
		worker.PullRequests = withPR(worker.PullRequests, pr)
	}
	usage, _, err := s.usage(ctx, rec, goal, members, nil)
	if err != nil {
		return err
	}
	if usage != nil {
		setUsage(worker, usage)
	}
	return nil
}

func setUsage(worker *domain.SwarmWorker, usage *domain.SwarmUsage) {
	// Subagents deleted since an earlier reading still leave the total short.
	subagents := func(u *domain.SwarmUsage) bool {
		return u != nil && slices.Contains(u.InexactReasons, domain.SwarmInexactSubagents)
	}
	if subagents(worker.Usage) && !subagents(usage) {
		usage.Exact, usage.InexactReasons = false, append(usage.InexactReasons, domain.SwarmInexactSubagents)
	}
	worker.Usage = usage
}

// recount gives an ended swarm's finished workers the usage recorded since they
// were saved, or only the given one, and reports whether any gained some. Usage
// can be recorded hours after the work. The saved count stays where the service
// has no more than it, as once the session was deleted.
func (s *Service) recount(ctx context.Context, swarm *domain.Swarm, only domain.SessionID) (gained bool, err error) {
	if swarm.State == domain.SwarmOpen {
		return false, nil
	}
	goal, err := s.readGoal(ctx, *swarm)
	if err != nil || goal.gone {
		return false, err
	}
	members := startedMembers(swarm.Workers, goal.holder)
	for i := range swarm.Workers {
		worker := &swarm.Workers[i]
		if stillRead(*worker, false) || worker.Reused || worker.EndedAt == nil || only != "" && worker.SessionID != only {
			continue
		}
		rec, found, err := s.store.GetSession(ctx, worker.SessionID)
		if err != nil {
			return gained, err
		}
		// What a terminal did since shows no turn that would end the count.
		if !found || domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat {
			continue
		}
		usage, unplaced, err := s.usage(ctx, rec, goal, members, worker.EndedAt)
		if err != nil {
			return gained, err
		}
		short := keepShown(usage, worker.Usage, unplaced)
		if rises(usage, worker.Usage) {
			if short && !lacksCounts(usage) {
				usage.Exact, usage.InexactReasons = false, append(usage.InexactReasons, domain.SwarmInexactMissingCounts)
			}
			setUsage(worker, usage)
			gained = true
		}
	}
	return gained, nil
}

// keepShown gives usage each saved sum it lacks or falls short of. A late reply
// without a price or one of its counts makes that sum unknown for all of them. short
// reports that usage has less of some count: work the saved count has is missing from it,
// so its price and models are too.
func keepShown(usage, saved *domain.SwarmUsage, unplaced bool) (short bool) {
	if usage == nil || saved == nil {
		return false
	}
	higher := func(now, before *int64) *int64 {
		if now != nil && before != nil && *now < *before {
			short = true
			return before
		}
		return cmp.Or(now, before)
	}
	usage.InputTokens = higher(usage.InputTokens, saved.InputTokens)
	usage.CachedInputTokens = higher(usage.CachedInputTokens, saved.CachedInputTokens)
	usage.OutputTokens = higher(usage.OutputTokens, saved.OutputTokens)
	if !short && !unplaced {
		usage.CostUSD = cmp.Or(usage.CostUSD, saved.CostUSD)
		return false
	}
	if saved.CostUSD != nil && (usage.CostUSD == nil || *usage.CostUSD < *saved.CostUSD) {
		usage.CostUSD = saved.CostUSD
	} else if short && saved.CostUSD == nil {
		usage.CostUSD = nil
	}
	if saved.Model == "" {
		return short
	}
	models := strings.Split(saved.Model, ", ")
	for _, model := range strings.Split(usage.Model, ", ") {
		models = appendNew(models, model)
	}
	usage.Model = strings.Join(models, ", ")
	return short
}

func lacksCounts(usage *domain.SwarmUsage) bool {
	return slices.Contains(usage.InexactReasons, domain.SwarmInexactMissingCounts)
}

// rises reports a count that says more than the saved one: more tokens, or for the
// same tokens a higher cost or that some are missing.
func rises(usage, saved *domain.SwarmUsage) bool {
	now, before := processed(usage), processed(saved)
	if now != before || usage == nil || saved == nil {
		return now > before
	}
	return usage.CostUSD != nil && (saved.CostUSD == nil || *usage.CostUSD > *saved.CostUSD) || lacksCounts(usage) && !lacksCounts(saved)
}

func processed(usage *domain.SwarmUsage) (total int64) {
	if usage == nil {
		return 0
	}
	for _, count := range []*int64{usage.InputTokens, usage.OutputTokens} {
		if count != nil {
			total += *count
		}
	}
	return total
}

// wentOn is when a session first went on after ended, or zero when it did not or
// ended is not given. The last reply's usage can carry a time after the finish.
func (s *Service) wentOn(ctx context.Context, id domain.SessionID, ended *time.Time) (time.Time, bool, error) {
	if ended == nil {
		return time.Time{}, false, nil
	}
	conversation, err := s.store.ConversationForSession(ctx, id)
	if err != nil {
		return time.Time{}, false, err
	}
	return s.store.SwarmNextWork(ctx, id, conversation.ID, *ended)
}

// usedBy is what a session used, only before that time when it is given.
func (s *Service) usedBy(ctx context.Context, id domain.SessionID, before time.Time) (rows []domain.UsageModelAggregate, unplaced bool, err error) {
	if !before.IsZero() {
		return s.store.SwarmUsageBefore(ctx, id, before)
	}
	rows, err = s.store.ListUsageModelAggregates(ctx, id)
	return rows, false, err
}

// usage counts what a session used, all of it or up to its first work after ended.
func (s *Service) usage(ctx context.Context, rec domain.SessionRecord, goal goalRead, members map[domain.SessionID]bool, ended *time.Time) (*domain.SwarmUsage, bool, error) {
	next, uncertain, err := s.wentOn(ctx, rec.ID, ended)
	if err != nil {
		return nil, false, err
	}
	rows, unplaced, err := s.usedBy(ctx, rec.ID, next)
	unplaced = unplaced || uncertain
	if err != nil || len(rows) == 0 && !unplaced {
		return nil, false, err
	}
	total := &domain.SwarmUsage{}
	var input, cached, output tally
	var models []string
	var events, priced, nanos int64
	for _, row := range rows {
		input.add(row.Tokens.InputTokens)
		cached.add(row.Tokens.CachedInputTokens)
		output.add(row.Tokens.OutputTokens)
		if row.ModelID != "" {
			models = appendNew(models, row.ModelID)
		}
		events, priced, nanos = events+row.Cost.EventCount, priced+row.Cost.PricedEventCount, nanos+row.Cost.PricedTotalNanos
	}
	total.InputTokens, total.CachedInputTokens, total.OutputTokens = input.total(), cached.total(), output.total()
	total.Model = strings.Join(models, ", ")
	if events > 0 && priced == events {
		cost := float64(nanos) / 1e9
		total.CostUSD = &cost
	}
	var reasons []domain.SwarmInexactReason
	if unplaced || input.missing || cached.missing || output.missing {
		reasons = append(reasons, domain.SwarmInexactMissingCounts)
	}
	outside, err := s.sentOtherWork(ctx, rec.ID, goal, members, ended)
	if err != nil {
		return nil, false, err
	}
	switch {
	case domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat:
		reasons = append(reasons, domain.SwarmInexactUnrecordedMessages)
	case outside:
		reasons = append(reasons, domain.SwarmInexactOtherWork)
	}
	subagents, err := s.store.SwarmSubagentCount(ctx, rec.ID, next)
	if err != nil {
		return nil, false, err
	}
	if subagents > 0 {
		reasons = append(reasons, domain.SwarmInexactSubagents)
	}
	total.Exact, total.InexactReasons = len(reasons) == 0, reasons
	return total, unplaced, nil
}

// sentOtherWork reports a message from a session outside this goal. A person's
// message counts as this goal's, and so does the brief that opened the chat.
// Messages after until, when it is given, are not looked at.
func (s *Service) sentOtherWork(ctx context.Context, worker domain.SessionID, goal goalRead, members map[domain.SessionID]bool, until *time.Time) (bool, error) {
	sends, err := s.store.SwarmSendsTo(ctx, worker)
	if err != nil {
		return false, err
	}
	now := s.now()
	for _, send := range sends {
		if until != nil && send.At.After(*until) {
			continue
		}
		if send.Opening || send.Sender == "" || members[send.Sender] || send.Sender == goal.holder && goal.during(send.At, now) {
			continue
		}
		return true, nil
	}
	return false, nil
}

// settle ends an open swarm once the reading says the goal is over.
func (s *Service) settle(swarm *domain.Swarm, goal goalRead, workersFinished time.Time) {
	turn := goal.turns[cmp.Or(goal.status.TurnID, swarm.TurnID)]
	switch {
	case goal.gone:
		swarm.State, swarm.ReasonCode = domain.SwarmFailed, domain.SwarmReasonGoalSessionDeleted
	case goal.status.Status == taskDone:
		swarm.State, swarm.Reason = domain.SwarmDone, ""
	case goal.status.Status == taskFailed && turn.StoppedAt != nil && turn.State != domain.TurnStateCompleted:
		swarm.State, swarm.Reason, swarm.StoppedBySessionID = domain.SwarmStopped, "", turn.StoppedBy
	case goal.status.Status == taskFailed:
		swarm.State, swarm.Reason = domain.SwarmFailed, goal.status.Reason
	default:
		return
	}
	// The stored finishes, not the time of noticing, so a restart does not move it.
	ended := workersFinished
	for _, turn := range goal.turns {
		if turn.CompletedAt != nil && turn.CompletedAt.After(ended) {
			ended = *turn.CompletedAt
		}
	}
	if ended.IsZero() {
		ended = s.now()
	}
	swarm.EndedAt = &ended
}

// CopyBeforeDelete records what a worker about to be permanently deleted did,
// in each record that lists it. The delete goes on whatever happens here.
// The delete's context is not used: the record is the daemon's own, and what the
// caller may read must not limit it.
func (s *Service) CopyBeforeDelete(_ context.Context, id domain.SessionID) {
	defer sentryobs.RecoverBackground()
	ctx, cancel := context.WithTimeout(context.Background(), s.copyLimit)
	defer cancel()
	release, err := s.holdWriting(ctx)
	if err != nil {
		s.log.Warn("worker not recorded before its delete", "session", id, "error", err)
		return
	}
	defer release()
	swarms, err := s.store.ListSwarms(ctx, domain.SwarmFilter{WorkerSessionID: id})
	if err != nil {
		s.log.Warn("worker not recorded before its delete", "session", id, "error", err)
		return
	}
	for _, swarm := range swarms {
		at := workerAt(&swarm, id)
		if at < 0 {
			continue
		}
		if err := s.copyDeleted(ctx, swarm, at); err != nil {
			s.log.Warn("worker not recorded before its delete", "session", id, "swarm", swarm.ID, "error", err)
			continue
		}
		// After the write: a sweep that took the count before this listed the
		// record without it.
		s.copies.Add(1)
	}
}

// copyDeleted reads the worker at index at into its record and saves it.
func (s *Service) copyDeleted(ctx context.Context, swarm domain.Swarm, at int) error {
	if !stillRead(swarm.Workers[at], swarm.State == domain.SwarmOpen) {
		gained, err := s.recount(ctx, &swarm, swarm.Workers[at].SessionID)
		if err != nil || !gained {
			return err
		}
		return s.store.SaveSwarmWorkers(ctx, swarm.ID, swarm.Workers)
	}
	goal, err := s.readGoal(ctx, swarm)
	if err != nil {
		return err
	}
	worker := &swarm.Workers[at]
	if _, err := s.readWorker(ctx, worker); err != nil {
		return err
	}
	if err := s.copyWorker(ctx, worker, goal, startedMembers(swarm.Workers, goal.holder)); err != nil {
		return err
	}
	// The workers alone, so a retry that reopened the record since costs nothing.
	return s.store.SaveSwarmWorkers(ctx, swarm.ID, swarm.Workers)
}

// Press is one press of Stop, of a queued goal's removal or of ending a session.
type Press struct {
	// Turn names the one queued turn being removed.
	Turn string
	// RunningOnly leaves queued turns unmarked, as ending a session does.
	RunningOnly bool
}

// Press marks the turns a press is about to end, before it ends them, so no
// reading finds them ended and unmarked. The returned call takes the press back,
// and is made only if the press did not work. A mark is removed once every press
// that relies on it is taken back.
func (s *Service) Press(ctx context.Context, by, session domain.SessionID, press Press) (undo func()) {
	s.pressMu.Lock()
	defer s.pressMu.Unlock()
	turns := []string{press.Turn}
	var marked, held []string
	var err error
	if press.Turn == "" {
		turns, err = s.store.SwarmStopTargets(ctx, session, press.RunningOnly)
	}
	if err == nil && len(turns) > 0 {
		marked, err = s.store.MarkTurnsStopped(ctx, turns, by, s.now())
	}
	if err != nil {
		s.log.Warn("stop not recorded", "session", session, "error", err)
	}
	for _, turn := range marked {
		delete(s.pressed, turn) // a new mark: earlier presses counted another one
	}
	for _, turn := range turns {
		if slices.Contains(marked, turn) || s.pressed[turn] > 0 {
			s.pressed[turn]++
			held = append(held, turn)
		}
	}
	return func() {
		s.pressMu.Lock()
		defer s.pressMu.Unlock()
		var unmark []string
		for _, turn := range held {
			s.pressed[turn]--
			if s.pressed[turn] <= 0 {
				delete(s.pressed, turn)
				unmark = append(unmark, turn)
			}
		}
		if len(unmark) == 0 {
			return
		}
		if err := s.store.UnmarkTurnsStopped(context.WithoutCancel(ctx), unmark); err != nil {
			s.log.Warn("refused stop still recorded", "session", session, "error", err)
		}
	}
}

// withPR adds or refreshes one pull request.
func withPR(prs []domain.SwarmPullRequest, pr domain.PullRequest) []domain.SwarmPullRequest {
	entry := domain.SwarmPullRequest{URL: pr.URL, Number: pr.Number, Title: pr.Title}
	i := slices.IndexFunc(prs, func(known domain.SwarmPullRequest) bool { return known.URL == pr.URL })
	if i < 0 {
		return append(prs, entry)
	}
	entry.Number, entry.Title = cmp.Or(entry.Number, prs[i].Number), cmp.Or(entry.Title, prs[i].Title)
	prs[i] = entry
	return prs
}

// tally sums one token metric and remembers a missing count.
type tally struct {
	sum     int64
	missing bool
}

func (t *tally) add(value *int64) {
	if value == nil {
		t.missing = true
		return
	}
	t.sum += *value
}

func (t tally) total() *int64 {
	if t.missing {
		return nil
	}
	return &t.sum
}

func appendNew(values []string, value string) []string {
	if value == "" || slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}
