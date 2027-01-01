package orchestratorevent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/pkg/prwatch"
)

var (
	errFollowUpNotOpen = apierr.Conflict("FOLLOW_UP_NOT_OPEN", "The follow-up already fired or was canceled", nil)
	errFollowUpKept    = apierr.Conflict("FOLLOW_UP_KEPT_ON_WORKER_PR", "Orchestrator keeps this watch while a worker is on the PR, so what it waits for can't change. Remove it, or add another watch", nil)
)

// ProjectFollowUpInput is what the user sets in the app: a reminder (At), or a watch for Event on a PR or a worker.
type ProjectFollowUpInput struct {
	At          time.Time
	PR          string
	WorkerID    domain.SessionID
	Event       string
	Instruction string
}

// FollowUpEdit changes what is not nil: the text, a reminder's time, or what a watch waits for.
type FollowUpEdit struct {
	Instruction *string
	At          *time.Time
	Event       *string
}

// OnUserChanged calls fn with each of the orchestrator's own follow-ups the user changed or removed.
func (s *FollowUps) OnUserChanged(fn func(domain.OrchestratorFollowUp)) {
	s.userChanged = fn
}

// ListProjectWithOwn is ListProject with the orchestrator's own open follow-ups.
func (s *FollowUps) ListProjectWithOwn(ctx context.Context, projectID domain.ProjectID) ([]domain.OrchestratorFollowUp, error) {
	return s.listProject(ctx, projectID, true)
}

// CreateProject sets a follow-up for the user.
func (s *FollowUps) CreateProject(ctx context.Context, projectID domain.ProjectID, in ProjectFollowUpInput) (domain.OrchestratorFollowUp, error) {
	if err := s.requireV2Project(ctx, projectID); err != nil {
		return domain.OrchestratorFollowUp{}, err
	}
	now := s.now().UTC()
	create := CreateFollowUpInput{Instruction: in.Instruction, RequestedBy: domain.FollowUpRequestedByUser, inApp: true}
	switch {
	case !in.At.IsZero() && in.PR == "" && in.WorkerID == "" && in.Event == "":
		if err := futureTime(in.At, now); err != nil {
			return domain.OrchestratorFollowUp{}, err
		}
		create.User, create.Delay = true, in.At.Sub(now)
	case in.At.IsZero() && in.PR != "" && in.WorkerID == "":
		create.PR, create.State = in.PR, in.Event
	case in.At.IsZero() && in.PR == "" && in.WorkerID != "" && watchableReport(in.Event):
		create.WorkerID, create.State = in.WorkerID, in.Event
	default:
		return domain.OrchestratorFollowUp{}, apierr.Invalid("INVALID_FOLLOW_UP", "Set a time, a pull request and its event, or a worker and done, blocked or silent", nil)
	}
	created, err := s.create(ctx, projectID, "", now, create)
	if err != nil {
		return domain.OrchestratorFollowUp{}, err
	}
	if err := s.attachPRWatch(ctx, created); err != nil {
		_, closeErr := s.store.CloseOrchestratorFollowUp(ctx, created.ID, domain.FollowUpCanceled, s.now().UTC())
		return domain.OrchestratorFollowUp{}, errors.Join(err, closeErr)
	}
	return created, nil
}

// attachPRWatch turns PR watch on for an orchestrator the user gave f, a PR watch that is only looked at while it is on.
func (s *FollowUps) attachPRWatch(ctx context.Context, f domain.OrchestratorFollowUp) error {
	if !f.ForPR() || f.MatchEvent == domain.PRWatchNeedsUser {
		return nil
	}
	return s.store.AttachPRWatch(ctx, f.ProjectID)
}

// watchableReport reports a worker state the user can wait for: the others need the worker to confirm a condition.
func watchableReport(state string) bool {
	return state == string(domain.ReportDone) || state == string(domain.ReportBlocked) || state == string(domain.ReportSilent)
}

func futureTime(at, now time.Time) error {
	switch {
	case !at.After(now):
		return apierr.Invalid("FOLLOW_UP_TIME_PAST", "The time has already passed", nil)
	case at.Sub(now) > MaxFollowUpDelay:
		return apierr.Invalid("FOLLOW_UP_TIME_TOO_FAR", "The time must be within the next 30 days", nil)
	}
	return nil
}

func (s *FollowUps) requireV2Project(ctx context.Context, projectID domain.ProjectID) error {
	if s.mode == nil || s.mode(ctx).WithDefault() != domain.OrchestratorModeV2 {
		return apierr.Invalid("FOLLOW_UPS_V2_ONLY", "Follow-ups are available in Orchestrator V2 only", nil)
	}
	_, ok, err := s.store.GetProject(ctx, string(projectID))
	if err == nil && !ok {
		err = apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project")
	}
	return err
}

func (s *FollowUps) projectFollowUp(ctx context.Context, projectID domain.ProjectID, id string) (domain.OrchestratorFollowUp, error) {
	f, ok, err := s.store.GetOrchestratorFollowUp(ctx, id)
	if err == nil && (!ok || f.ProjectID != projectID) {
		err = apierr.NotFound("FOLLOW_UP_NOT_FOUND", "Unknown follow-up")
	}
	return f, err
}

// EditProject changes one of a project's open follow-ups for the user. Who it belongs to stays.
func (s *FollowUps) EditProject(ctx context.Context, projectID domain.ProjectID, id string, edit FollowUpEdit) (domain.OrchestratorFollowUp, error) {
	if err := s.requireV2Project(ctx, projectID); err != nil {
		return domain.OrchestratorFollowUp{}, err
	}
	for range 3 {
		before, err := s.projectFollowUp(ctx, projectID, id)
		if err != nil {
			return domain.OrchestratorFollowUp{}, err
		}
		if before.Status != domain.FollowUpOpen {
			return domain.OrchestratorFollowUp{}, errFollowUpNotOpen
		}
		after, err := s.edited(ctx, before, edit)
		if err != nil || after == before {
			return after, err
		}
		saved, err := s.saveEdit(ctx, before, after)
		if errors.Is(err, domain.ErrFollowUpChanged) {
			continue
		}
		if err != nil {
			return domain.OrchestratorFollowUp{}, err
		}
		if saved.RequestedBy == domain.FollowUpRequestedByOrchestrator && s.userChanged != nil {
			s.userChanged(saved)
		}
		if s.created != nil {
			s.created()
		}
		return saved, nil
	}
	return domain.OrchestratorFollowUp{}, apierr.Conflict("FOLLOW_UP_CHANGED", "The follow-up keeps changing. Try again", nil)
}

func (s *FollowUps) edited(ctx context.Context, f domain.OrchestratorFollowUp, edit FollowUpEdit) (domain.OrchestratorFollowUp, error) {
	if edit.Instruction != nil {
		text, err := followUpInstruction(*edit.Instruction)
		if err != nil {
			return domain.OrchestratorFollowUp{}, err
		}
		f.Instruction = text
	}
	if edit.At != nil && !edit.At.Equal(f.DueAt) {
		if f.Kind != domain.FollowUpTimer {
			return domain.OrchestratorFollowUp{}, apierr.Invalid("INVALID_FOLLOW_UP", "Only a reminder has a time", nil)
		}
		if err := futureTime(*edit.At, s.now()); err != nil {
			return domain.OrchestratorFollowUp{}, err
		}
		f.DueAt = edit.At.UTC()
	}
	if edit.Event == nil || *edit.Event == f.MatchState || *edit.Event == string(f.MatchEvent) {
		return f, nil
	}
	switch {
	case f.ForPR():
		return s.withPREvent(ctx, f, domain.FollowUpEvent(*edit.Event))
	case f.Kind == domain.FollowUpEventWatch && !f.ForUser() && watchableReport(*edit.Event):
		if f.Conditional() {
			f.DueAt = time.Time{}
		}
		f.MatchState = *edit.Event
		return f, nil
	}
	return domain.OrchestratorFollowUp{}, apierr.Invalid("INVALID_FOLLOW_UP", "This follow-up can't wait for that", nil)
}

// withPREvent makes the PR watch f wait for event, counting only what happens from now on.
func (s *FollowUps) withPREvent(ctx context.Context, f domain.OrchestratorFollowUp, event domain.FollowUpEvent) (domain.OrchestratorFollowUp, error) {
	ref, ok := domain.ParsePRWatchRef(f.RelatedRef)
	if !ok || !domain.ValidPRWatchEvent(event) {
		return domain.OrchestratorFollowUp{}, apierr.Invalid("INVALID_FOLLOW_UP", "A PR watch can't wait for that", nil)
	}
	if !f.DueAt.IsZero() {
		return domain.OrchestratorFollowUp{}, errFollowUpNotOpen
	}
	if err := s.refuseKeptOnWorkerPR(ctx, f, ref); err != nil {
		return domain.OrchestratorFollowUp{}, err
	}
	baseline := s.prWatching.Load()
	if baseline == nil || *baseline == nil {
		return domain.OrchestratorFollowUp{}, errPRWatchUnavailable
	}
	f.MatchEvent = event
	if event == domain.OrchestratorPRWatchClosed {
		return f, nil
	}
	seen, err := (*baseline)(ctx, ref, event)
	if err != nil {
		return domain.OrchestratorFollowUp{}, apierr.Conflict("PR_WATCH_UNAVAILABLE", "Could not read the PR as it is now. Try again later. "+err.Error(), nil)
	}
	if event == domain.PRWatchCIFinished {
		if seen, err = s.withLastReportedCI(ctx, f.ProjectID, ref, seen); err != nil {
			return domain.OrchestratorFollowUp{}, err
		}
	}
	f.PRSeen = seen
	return f, nil
}

// refuseKeptOnWorkerPR refuses the needs_user watch Orchestrator keeps on a worker's PR: it would be set again next to
// the changed one.
func (s *FollowUps) refuseKeptOnWorkerPR(ctx context.Context, f domain.OrchestratorFollowUp, ref domain.PRWatchRef) error {
	if f.MatchEvent != domain.PRWatchNeedsUser || f.RequestedBy != domain.FollowUpRequestedByOrchestrator {
		return nil
	}
	tracked, err := s.store.ListTrackedPRs(ctx)
	if err != nil {
		return err
	}
	var seen prwatch.Seen
	if f.PRSeen != "" {
		_ = json.Unmarshal([]byte(f.PRSeen), &seen)
	}
	if tracked[ref.Key()].Handled || seen.Needs.Worked {
		return errFollowUpKept
	}
	return nil
}

// withLastReportedCI adds the CI result the orchestrator last told of the PR to seen, unless seen has one.
func (s *FollowUps) withLastReportedCI(ctx context.Context, projectID domain.ProjectID, ref domain.PRWatchRef, seen string) (string, error) {
	last, err := s.lastReportedCI(ctx, projectID, ref)
	if err != nil || last == "" {
		return seen, err
	}
	var now, told prwatch.Seen
	if err := errors.Join(json.Unmarshal([]byte(seen), &now), json.Unmarshal([]byte(last), &told)); err != nil {
		return "", errors.Errorf("read what the PR watch saw: %w", err)
	}
	if now.ReportedCI != "" {
		return seen, nil
	}
	now.ReportedCI = told.ReportedCI
	data, err := json.Marshal(now)
	return string(data), err
}

func (s *FollowUps) saveEdit(ctx context.Context, before, after domain.OrchestratorFollowUp) (domain.OrchestratorFollowUp, error) {
	if after.MatchEvent != before.MatchEvent {
		if err := s.attachPRWatch(ctx, after); err != nil {
			return domain.OrchestratorFollowUp{}, err
		}
	}
	saved, err := s.storeEdit(ctx, before, after)
	switch {
	case errors.Is(err, domain.ErrFollowUpNotOpen):
		return domain.OrchestratorFollowUp{}, errFollowUpNotOpen
	case errors.Is(err, domain.ErrDuplicatePRWatch):
		return domain.OrchestratorFollowUp{}, apierr.Conflict("PR_ALREADY_WATCHED", "This PR is already watched for that", nil)
	case err != nil || !saved.Conditional() || saved.Instruction == before.Instruction:
		return saved, err
	}
	ask := saved
	ask.CreatedAt = s.now().UTC()
	replaces := "This replaces the earlier request with the ID " + ask.ID + ". What that one asked for no longer counts, so don't report it.\n\n"
	if err := s.tellWorker(ctx, ask, replaces); err != nil {
		_, undoErr := s.storeEdit(ctx, saved, before)
		return domain.OrchestratorFollowUp{}, errors.Join(apierr.Conflict("FOLLOW_UP_WORKER_UNREACHABLE",
			"Could not ask the worker to confirm the new condition, so nothing was changed: "+err.Error(), nil), undoErr)
	}
	return saved, nil
}

// storeEdit writes an edit while no wake is being delivered, so a wake never carries half of it.
func (s *FollowUps) storeEdit(ctx context.Context, before, after domain.OrchestratorFollowUp) (saved domain.OrchestratorFollowUp, err error) {
	save := func() { saved, err = s.store.EditOrchestratorFollowUp(ctx, before, after) }
	if s.serialize == nil {
		save()
	} else if serr := s.serialize(ctx, save); serr != nil {
		return domain.OrchestratorFollowUp{}, serr
	}
	return saved, err
}

// changedFollowUp is what a wake still has to tell of one of the orchestrator's own follow-ups; wakeKey is the wake that
// carries it.
type changedFollowUp struct {
	id, text, wakeKey string
}

// FollowUpChanged hears that the user changed or removed one of the orchestrator's own follow-ups. It wakes nobody: the
// next wake says it. Until then, and after a restart, the wake's list of open follow-ups shows it as it is.
func (o *Outcomes) FollowUpChanged(f domain.OrchestratorFollowUp) {
	text := "The user changed your follow-up " + f.ID + ". It is now: " + strings.TrimPrefix(followUpSummary(f), f.ID+": ")
	if f.Status != domain.FollowUpOpen {
		text = "The user removed your follow-up " + followUpSummary(f) + "\nIt will not fire."
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := slices.DeleteFunc(o.changedFollowUps[f.ProjectID], func(c changedFollowUp) bool { return c.id == f.ID })
	o.changedFollowUps[f.ProjectID] = append(changed, changedFollowUp{id: f.ID, text: text})
}

func (o *Outcomes) followUpNote(projectID domain.ProjectID, wakeKey string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := o.changedFollowUps[projectID]
	lines := make([]string, len(changed))
	for i := range changed {
		changed[i].wakeKey = wakeKey
		lines[i] = changed[i].text
	}
	return strings.Join(lines, "\n")
}

func (o *Outcomes) followUpsToldByWake(projectID domain.ProjectID, wakeKey string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.changedFollowUps[projectID] = slices.DeleteFunc(o.changedFollowUps[projectID], func(c changedFollowUp) bool { return c.wakeKey == wakeKey })
}
