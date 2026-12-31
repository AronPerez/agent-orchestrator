package report

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionartifacts"
	"github.com/aoagents/agent-orchestrator/backend/internal/verification"
	"github.com/aoagents/agent-orchestrator/backend/internal/workspacesnapshot"
	"github.com/aoagents/agent-orchestrator/backend/pkg/orchestratorv2"
)

// Store is the report service's persistence and ownership boundary.
type Store interface {
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	GetProject(context.Context, string) (domain.ProjectRecord, bool, error)
	ListSessionWorktrees(context.Context, domain.SessionID) ([]domain.SessionWorktreeRecord, error)
	CreateReportWithContractOutcome(context.Context, domain.ReportRecord, domain.SessionContractOutcome) (domain.ReportRecord, error)
	CreateReportWithContractOutcomeOnce(context.Context, domain.ReportRecord, domain.SessionContractOutcome) (domain.ReportRecord, bool, error)
}

// Verifier runs project-owned commands through the daemon-wide per-project
// gate. The concrete verification.Runner is shared with future verification
// callers rather than recreated per report.
type Verifier interface {
	Run(context.Context, verification.Request) (verification.Result, error)
}

// EvidenceArtifacts registers generated verification evidence with the
// session artifact index. Unregister is the compensating operation when the
// report transaction fails after registration.
type EvidenceArtifacts interface {
	Register(context.Context, domain.SessionID, string) error
	Unregister(context.Context, domain.SessionID, string) error
}

// CreateInput is the validated caller payload before AO-derived ownership and deadlines.
type CreateInput struct {
	// WaitingOnSessionID is the session a waiting report waits for; empty names none.
	WaitingOnSessionID domain.SessionID

	SessionID domain.SessionID
	State     domain.ReportState
	Note      string
	Message   string
	Outputs   []domain.ReportOutput
	// FollowUpID names an open follow-up aimed at this worker; the report closes it.
	FollowUpID string
	// WaitingFor is how long a waiting report expects the wait to last; zero names no duration.
	WaitingFor time.Duration
}

// Bounds of ao report --waiting --for.
const (
	MinWaitingFor = domain.MinReportWaitingFor
	MaxWaitingFor = domain.MaxReportWaitingFor
)

// ArtifactRecorder shows a reported artifact in the worker's chat thread. It
// is best effort: it skips what it cannot show and never fails the report.
type ArtifactRecorder interface {
	RecordReportedArtifact(ctx context.Context, id domain.SessionID, reference string)
}

// RoutineOutputs hands a routine worker's reported outputs to its orchestrator, since the worker is hidden and later removed.
// It returns the outputs as the orchestrator now has them, and is best effort: what it cannot hand over stays as reported.
type RoutineOutputs interface {
	AdoptRoutineOutputs(ctx context.Context, worker domain.SessionRecord, orchestrator domain.SessionID, outputs []domain.ReportOutput) []domain.ReportOutput
}

// Service validates and creates durable worker reports.
type Service struct {
	agents            ports.AgentResolver
	store             Store
	now               func() time.Time
	newID             func() string
	onCreated         func(context.Context, domain.ReportRecord)
	artifacts         ArtifactRecorder
	verifier          Verifier
	evidenceArtifacts EvidenceArtifacts
	dataDir           string
	workspaceSnapshot func(context.Context, string, []domain.SessionWorktreeRecord) (string, error)
	serialize         func(context.Context, func()) error
	routine           RoutineOutputs
	mode              func(context.Context) domain.OrchestratorMode
	orchestrated      func(context.Context, domain.ProjectID) bool
}

// Deps configures a Service. Artifacts is optional.
type Deps struct {
	Agents            ports.AgentResolver
	Store             Store
	Now               func() time.Time
	NewID             func() string
	OnCreated         func(context.Context, domain.ReportRecord)
	Artifacts         ArtifactRecorder
	Verifier          Verifier
	EvidenceArtifacts EvidenceArtifacts
	DataDir           string
	WorkspaceSnapshot func(context.Context, string, []domain.SessionWorktreeRecord) (string, error)
	Serialize         func(context.Context, func()) error
	RoutineOutputs    RoutineOutputs
	Mode              func(context.Context) domain.OrchestratorMode
	Orchestrated      func(context.Context, domain.ProjectID) bool
}

// New constructs a report Service.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = func() string { return "rpt_" + uuid.NewString() }
	}
	if d.WorkspaceSnapshot == nil {
		d.WorkspaceSnapshot = workspacesnapshot.Capture
	}
	return &Service{
		store: d.Store, agents: d.Agents, now: d.Now, newID: d.NewID, onCreated: d.OnCreated, artifacts: d.Artifacts,
		verifier: d.Verifier, evidenceArtifacts: d.EvidenceArtifacts, dataDir: d.DataDir,
		workspaceSnapshot: d.WorkspaceSnapshot,
		serialize:         d.Serialize, routine: d.RoutineOutputs, mode: d.Mode, orchestrated: d.Orchestrated,
	}
}

// CreateImmediateOnce persists an internal coordination report with an
// immediate delivery deadline and a deterministic ID derived from key. Replays
// return the existing report and do not publish a second creation event.
func (s *Service) CreateImmediateOnce(ctx context.Context, input CreateInput, key string) (domain.ReportRecord, error) {
	if s == nil || s.store == nil {
		return domain.ReportRecord{}, errors.New("report: store is required")
	}
	if key == "" {
		return domain.ReportRecord{}, errors.New("report: idempotency key is required")
	}
	if input.SessionID == "" {
		return domain.ReportRecord{}, apierr.Invalid("INVALID_REPORT_SESSION", "Worker session id is required", nil)
	}
	if err := domain.ValidateReportContent(input.State, input.Note, input.Message, input.Outputs); err != nil {
		return domain.ReportRecord{}, apierr.Invalid("INVALID_REPORT", "Report state, note, message, or outputs are invalid", nil)
	}
	session, ok, err := s.store.GetSession(ctx, input.SessionID)
	if err != nil {
		return domain.ReportRecord{}, err
	}
	if !ok {
		return domain.ReportRecord{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	if session.Kind != domain.KindWorker {
		return domain.ReportRecord{}, apierr.Invalid("REPORT_WORKER_REQUIRED", "Reports can only be created by worker sessions", nil)
	}
	target, _, err := s.reportTarget(ctx, session)
	if err != nil {
		return domain.ReportRecord{}, err
	}
	now := s.now().UTC()
	sum := sha256.Sum256([]byte(key))
	rec := domain.ReportRecord{
		FiledUnder: &session.ManagerSessionID,

		ID: fmt.Sprintf("%s%x", domain.StallReportIDPrefix, sum[:16]), SessionID: session.ID, ProjectID: session.ProjectID, TargetSessionID: target,
		State: input.State, Note: input.Note, Message: input.Message, Outputs: input.Outputs,
		CreatedAt: now, DeliveryState: domain.ReportPending, AvailableAt: now, RepeatCount: 1,
	}
	created, inserted, err := s.createOnceAndClassify(ctx, rec, domain.SessionContractOutcomeNone)
	if err != nil {
		return created, err
	}
	if inserted {
		s.recordArtifacts(ctx, created)
	}
	return created, nil
}

// ListProject returns persisted report facts ordered by created_at then id,
// with each report's outputs in persisted position order. It never claims,
// acknowledges, schedules, or otherwise mutates report delivery state. Naming
// sessions reads only their reports.
func (s *Service) ListProject(ctx context.Context, projectID domain.ProjectID, sessions ...domain.SessionID) ([]domain.ReportRecord, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("report: store is required")
	}
	if projectID == "" {
		return nil, apierr.Invalid("REPORT_PROJECT_REQUIRED", "Project id is required", nil)
	}
	reader, ok := s.store.(interface {
		ListReportsByProject(context.Context, domain.ProjectID) ([]domain.ReportRecord, error)
		ListReportsBySession(context.Context, domain.SessionID) ([]domain.ReportRecord, error)
	})
	if !ok {
		return nil, errors.New("report: project reader is required")
	}
	var reports []domain.ReportRecord
	if len(sessions) == 0 {
		all, err := reader.ListReportsByProject(ctx, projectID)
		if err != nil {
			return nil, err
		}
		reports = all
	}
	slices.Sort(sessions)
	for _, id := range slices.Compact(sessions) {
		own, err := reader.ListReportsBySession(ctx, id)
		if err != nil {
			return nil, err
		}
		reports = append(reports, slices.DeleteFunc(own, func(r domain.ReportRecord) bool { return r.ProjectID != projectID })...)
	}
	sort.SliceStable(reports, func(i, j int) bool {
		if reports[i].CreatedAt.Equal(reports[j].CreatedAt) {
			return reports[i].ID < reports[j].ID
		}
		return reports[i].CreatedAt.Before(reports[j].CreatedAt)
	})
	return reports, nil
}

// Create validates ownership and persists one pending report. Reports are
// coordination claims and never mutate authoritative worker lifecycle state.
func (s *Service) Create(ctx context.Context, input CreateInput) (domain.ReportRecord, error) {
	if s == nil || s.store == nil {
		return domain.ReportRecord{}, errors.New("report: store is required")
	}
	if input.SessionID == "" {
		return domain.ReportRecord{}, apierr.Invalid("INVALID_REPORT_SESSION", "Worker session id is required", nil)
	}
	session, ok, err := s.store.GetSession(ctx, input.SessionID)
	if err != nil {
		return domain.ReportRecord{}, err
	}
	if !ok {
		return domain.ReportRecord{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	if session.RequestedOutput != domain.RequestedOutputRoutine && utf8.RuneCountInString(input.Note) > domain.MaxReportTextCharacters {
		return domain.ReportRecord{}, apierr.Invalid("REPORT_NOTE_TOO_LONG", fmt.Sprintf("A note is at most %d characters; only a routine worker's done note can be longer. Shorten it and report again.", domain.MaxReportTextCharacters), nil)
	}
	if session.Kind != domain.KindWorker {
		return domain.ReportRecord{}, apierr.Invalid("REPORT_WORKER_REQUIRED", "Reports can only be created by worker sessions", nil)
	}

	target, managerTakesReports, err := s.reportTarget(ctx, session)
	if err != nil {
		return domain.ReportRecord{}, err
	}
	if input.FollowUpID != "" && target != "" && session.ManagerSessionID != "" && s.checkFollowUp(ctx, session, input.FollowUpID) == nil {
		target = "" // The orchestrator asked before the worker got this manager.
	}
	if input, err = s.stateForMode(ctx, input, session, target); err != nil {
		return domain.ReportRecord{}, err
	}
	if err := s.checkWaitingOn(ctx, session, input); err != nil {
		return domain.ReportRecord{}, err
	}
	if err := domain.ValidateRoutineReportContent(input.State, input.Note, input.Message, input.Outputs); err != nil {
		return domain.ReportRecord{}, apierr.Invalid("INVALID_REPORT", "Report state, note, message, or outputs are invalid", nil)
	}
	if session.ProjectID == "" && (target == "" || !managerTakesReports) {
		return domain.ReportRecord{}, apierr.Invalid("REPORT_PROJECT_REQUIRED", "This worker has no project. Standalone reports need a local manager that can receive them.", nil)
	}

	reportID := s.newID()
	verificationFact, cleanupEvidence, err := s.verifyDone(ctx, reportID, session, input.State)
	if err != nil {
		return domain.ReportRecord{}, err
	}
	now := s.now().UTC()
	availableAt := domain.ReportDueAt(input.State, now)
	var settlementDeadline time.Time
	if input.State == domain.ReportDone {
		settlementDeadline = availableAt
	}
	if input.WaitingFor > 0 {
		settlementDeadline = now.Add(input.WaitingFor)
	}
	if s.routine != nil && input.State == domain.ReportDone && session.RequestedOutput == domain.RequestedOutputRoutine {
		if orchestrator, err := s.routineOrchestrator(ctx, session); err != nil {
			return domain.ReportRecord{}, err
		} else if orchestrator != "" {
			input.Outputs = s.routine.AdoptRoutineOutputs(ctx, session, orchestrator, input.Outputs)
		}
	}
	rec := domain.ReportRecord{
		FiledUnder:         &session.ManagerSessionID,
		WaitingOnSessionID: input.WaitingOnSessionID,

		ID: reportID, SessionID: session.ID, ProjectID: session.ProjectID, TargetSessionID: target,
		State: input.State, Note: input.Note, Message: input.Message, Outputs: input.Outputs,
		CreatedAt: now, DeliveryState: domain.ReportPending, AvailableAt: availableAt,
		SettlementDeadline: settlementDeadline, RepeatCount: 1, Verification: verificationFact, FollowUpID: input.FollowUpID,
	}
	if input.FollowUpID != "" && !input.State.AnswersFollowUp() {
		return domain.ReportRecord{}, apierr.Invalid("REPORT_FOLLOW_UP_STATE", "--follow-up goes with --done or --blocked: only those close a follow-up", nil)
	}
	if input.FollowUpID != "" && target != "" {
		// The report goes to the parent session, so the orchestrator's follow-up could
		// close without the orchestrator ever seeing the answer.
		return domain.ReportRecord{}, apierr.Invalid("REPORT_FOLLOW_UP_TARGET",
			"--follow-up answers the orchestrator, but this report goes to your parent session; send it without --follow-up", nil)
	}
	// Checked in the same serialized step that fires the watch, so only one confirmation succeeds.
	var check func() error
	if input.FollowUpID != "" {
		check = func() error { return s.checkFollowUp(ctx, session, input.FollowUpID) }
	}
	created, err := s.createAndClassify(ctx, rec, contractOutcomeForReport(session, input.State, verificationFact), check)
	if err != nil {
		if cleanupEvidence != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = errors.Join(err, cleanupEvidence(cleanupCtx))
			cancel()
		}
		return created, err
	}
	if created.Verification != nil && verificationFact != nil {
		created.Verification.OutputTail = verificationFact.OutputTail
	}
	// Synchronous on purpose: ao report --done is often the agent's last tool
	// call, so a goroutine would race the turn's completion and could drop the
	// artifact or put it on the next turn.
	s.recordArtifacts(ctx, created)
	return created, nil
}

func (s *Service) verifyDone(ctx context.Context, reportID string, session domain.SessionRecord, state domain.ReportState) (*domain.ReportVerification, func(context.Context) error, error) {
	if state != domain.ReportDone || session.ProjectID == "" || s.verifier == nil {
		return nil, nil, nil
	}
	project, ok, err := s.store.GetProject(ctx, string(session.ProjectID))
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, errors.Errorf("report: project %s not found", session.ProjectID)
	}
	if !hasVerificationCommands(project.Config.Verify) {
		return nil, nil, nil
	}
	if s.evidenceArtifacts == nil {
		return nil, nil, errors.New("report: verification artifact registrar is required")
	}

	interactionAt := session.Metadata.LatestUserPromptAt
	if session.Metadata.LatestInteractionAt.After(interactionAt) {
		interactionAt = session.Metadata.LatestInteractionAt
	}
	revisionBefore := s.captureWorkspaceSnapshot(ctx, session)
	startedAt := s.now().UTC()
	result, runErr := s.verifier.Run(ctx, verification.Request{
		ProjectID: session.ProjectID, WorkspacePath: session.Metadata.WorkspacePath,
		Commands: project.Config.Verify, Env: project.Config.Env,
	})
	if ctx.Err() != nil {
		return nil, nil, errors.Join(runErr, ctx.Err())
	}
	if result.StartedAt.IsZero() {
		result.StartedAt = startedAt
	}
	if result.CompletedAt.IsZero() {
		result.CompletedAt = s.now().UTC()
	}
	revisionAfter := s.captureWorkspaceSnapshot(ctx, session)
	workspaceRevision := ""
	if revisionBefore != "" && revisionBefore == revisionAfter {
		workspaceRevision = revisionAfter
	}
	verificationState := domain.ReportVerificationFailed
	if result.Passed && runErr == nil {
		verificationState = domain.ReportVerificationPassed
	}
	outputTail := ""
	if verificationState == domain.ReportVerificationFailed {
		outputTail = result.OutputTail
		if outputTail == "" && runErr != nil {
			outputTail = runErr.Error()
		}
	}
	reference, artifactDir, err := s.writeVerificationEvidence(session, reportID, verificationState, result, runErr)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func(cleanupCtx context.Context) error {
		return errors.Join(s.evidenceArtifacts.Unregister(cleanupCtx, session.ID, reference), removeEvidence(artifactDir, reference))
	}
	if err := s.evidenceArtifacts.Register(ctx, session.ID, reference); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		cleanupErr := cleanup(cleanupCtx)
		cancel()
		return nil, nil, errors.Join(err, cleanupErr)
	}
	return &domain.ReportVerification{
		State: verificationState, Evidence: reference, StartedAt: result.StartedAt,
		CompletedAt: result.CompletedAt, WorkspaceRevision: workspaceRevision,
		InteractionAt: interactionAt, OutputTail: outputTail,
	}, cleanup, nil
}

func (s *Service) captureWorkspaceSnapshot(ctx context.Context, session domain.SessionRecord) string {
	worktrees, err := s.store.ListSessionWorktrees(ctx, session.ID)
	if err != nil {
		return ""
	}
	revision, err := s.workspaceSnapshot(ctx, session.Metadata.WorkspacePath, worktrees)
	if err != nil {
		return ""
	}
	return revision
}

func hasVerificationCommands(commands []string) bool {
	for _, step := range commands {
		_, command, _ := domain.ParseTimedScriptCommand(step)
		if strings.TrimSpace(command) != "" {
			return true
		}
	}
	return false
}

func (s *Service) writeVerificationEvidence(session domain.SessionRecord, reportID string, state domain.ReportVerificationState, result verification.Result, runErr error) (string, string, error) {
	if reportID == "" || filepath.Base(reportID) != reportID || strings.Contains(reportID, `\`) {
		return "", "", errors.New("report: invalid verification report id")
	}
	artifactDir := strings.TrimSpace(session.Metadata.ArtifactDir)
	if artifactDir == "" {
		artifactDir = sessionartifacts.Dir(s.dataDir, session.ID)
	}
	if artifactDir == "" {
		return "", "", errors.New("report: verification artifact directory is required")
	}
	reference := filepath.ToSlash(filepath.Join("verification", reportID+".txt"))
	var evidence strings.Builder
	fmt.Fprintf(&evidence, "Verification: %s\nStarted: %s\nCompleted: %s\n", state, result.StartedAt.Format(time.RFC3339Nano), result.CompletedAt.Format(time.RFC3339Nano))
	if result.FailedStep > 0 {
		fmt.Fprintf(&evidence, "Failed step: %d\nTimed out: %t\n", result.FailedStep, result.TimedOut)
	}
	if runErr != nil {
		fmt.Fprintf(&evidence, "Error: %v\n", runErr)
	}
	if result.OutputTail != "" {
		evidence.WriteString("\nOutput tail:\n")
		evidence.WriteString(result.OutputTail)
		if !strings.HasSuffix(result.OutputTail, "\n") {
			evidence.WriteByte('\n')
		}
	}
	if err := writeEvidenceFile(artifactDir, reference, evidence.String()); err != nil {
		return "", "", err
	}
	return reference, artifactDir, nil
}

func writeEvidenceFile(artifactDir, reference, contents string) (err error) {
	root, err := openEvidenceRoot(artifactDir, true)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	name := filepath.FromSlash(reference)
	dir := filepath.Dir(name)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return errors.Errorf("create verification evidence directory: %w", err)
	}
	info, err := root.Lstat(dir)
	if err != nil {
		return errors.Errorf("inspect verification evidence directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("report: verification evidence directory is not a regular directory")
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.Errorf("create verification evidence: %w", err)
	}
	written := false
	defer func() {
		_ = file.Close()
		if !written {
			_ = root.Remove(name)
		}
	}()
	if _, err := file.WriteString(contents); err != nil {
		return errors.Errorf("write verification evidence: %w", err)
	}
	if err := file.Close(); err != nil {
		return errors.Errorf("close verification evidence: %w", err)
	}
	written = true
	return nil
}

func openEvidenceRoot(dir string, create bool) (*os.Root, error) {
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, errors.Errorf("create verification artifact directory: %w", err)
		}
	}
	before, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) && !create {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, errors.Errorf("inspect verification artifact directory: %w", err)
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("report: verification artifact directory is not a regular directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.Errorf("open verification artifact directory: %w", err)
	}
	after, err := root.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		_ = root.Close()
		if err != nil {
			return nil, errors.Errorf("verify verification artifact directory: %w", err)
		}
		return nil, errors.New("report: verification artifact directory changed while opening")
	}
	return root, nil
}

func removeEvidence(artifactDir, reference string) error {
	root, err := openEvidenceRoot(artifactDir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	err = root.Remove(filepath.FromSlash(reference))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// SubagentReport is what AO reports for a subagent, or for a worker whose question its orchestrator sees first.
type SubagentReport struct {
	// ID is fixed per turn or question, so each is reported once.
	ID    string
	State domain.ReportState
	Note  string
	// Silent records the report without sending it.
	Silent bool
}

// FileForSubagent reports for a subagent to the session that started it, and for a worker to its orchestrator.
func (s *Service) FileForSubagent(ctx context.Context, subagent domain.SessionRecord, report SubagentReport) error {
	target, _, err := s.reportTarget(ctx, subagent)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	rec := domain.ReportRecord{
		ID: report.ID, SessionID: subagent.ID, ProjectID: subagent.ProjectID, TargetSessionID: target,
		State: report.State, Note: report.Note, CreatedAt: now, DeliveryState: domain.ReportPending, AvailableAt: now, RepeatCount: 1,
	}
	if report.Silent {
		rec.DeliveryState = domain.ReportAbandoned
	}
	if report.State == domain.ReportDone {
		rec.SettlementDeadline = now.Add(domain.ReportSettlementWindow)
		rec.AvailableAt = rec.SettlementDeadline
	}
	_, _, err = s.createOnceAndClassify(ctx, rec, domain.SessionContractOutcomeNone)
	return err
}

func (s *Service) recordArtifacts(ctx context.Context, rec domain.ReportRecord) {
	if s.artifacts == nil {
		return
	}
	for _, output := range rec.Outputs {
		if output.Kind == domain.ReportOutputArtifact {
			s.artifacts.RecordReportedArtifact(ctx, rec.SessionID, output.Reference)
		}
	}
}

func contractOutcomeForReport(session domain.SessionRecord, state domain.ReportState, verificationFact *domain.ReportVerification) domain.SessionContractOutcome {
	if session.Goal == "" || session.TimeboxDeadlineAt == nil || session.ContractOutcome != domain.SessionContractOutcomeNone {
		return domain.SessionContractOutcomeNone
	}
	switch state {
	case domain.ReportDone:
		if verificationFact != nil && verificationFact.State != domain.ReportVerificationPassed {
			return domain.SessionContractOutcomeNone
		}
		return domain.SessionContractOutcomeMet
	case domain.ReportNeedsInput, domain.ReportStuck, domain.ReportBlocked:
		return domain.SessionContractOutcomeBlocked
	default:
		return domain.SessionContractOutcomeNone
	}
}

func (s *Service) createAndClassify(ctx context.Context, rec domain.ReportRecord, outcome domain.SessionContractOutcome, check func() error) (created domain.ReportRecord, err error) {
	run := func() {
		if check != nil {
			if err = check(); err != nil {
				return
			}
		}
		created, err = s.store.CreateReportWithContractOutcome(ctx, rec, outcome)
		if err == nil && s.onCreated != nil {
			s.onCreated(ctx, created)
		}
	}
	if s.serialize != nil {
		if waitErr := s.serialize(ctx, run); waitErr != nil {
			return domain.ReportRecord{}, waitErr
		}
	} else {
		run()
	}
	return created, err
}

func (s *Service) createOnceAndClassify(ctx context.Context, rec domain.ReportRecord, outcome domain.SessionContractOutcome) (created domain.ReportRecord, inserted bool, err error) {
	run := func() {
		created, inserted, err = s.store.CreateReportWithContractOutcomeOnce(ctx, rec, outcome)
		if err == nil && inserted && s.onCreated != nil {
			s.onCreated(ctx, created)
		}
	}
	if s.serialize != nil {
		if waitErr := s.serialize(ctx, run); waitErr != nil {
			return domain.ReportRecord{}, false, waitErr
		}
	} else {
		run()
	}
	return created, inserted, err
}
func (s *Service) reportTarget(ctx context.Context, worker domain.SessionRecord) (domain.SessionID, bool, error) {
	id := worker.Manager()
	if id == "" {
		return "", false, nil
	}
	manager, found, err := s.store.GetSession(ctx, id)
	if err != nil {
		return "", false, err
	}
	takes := found && manager.TakesReports()
	if takes && worker.ProjectID == "" && domain.NormalizeSessionMode(manager.Mode) == domain.SessionModeTUI {
		takes = s.terminalTakesReports(manager.Harness)
	}
	return domain.ReportTarget(worker, manager, found), takes, nil
}

func (s *Service) terminalTakesReports(harness domain.AgentHarness) bool {
	if s.agents == nil {
		return false
	}
	agent, registered := s.agents.Agent(harness)
	signaler, ok := agent.(ports.SemanticMessageAcceptanceSignaler)
	return registered && ok && signaler.EmitsSemanticMessageAcceptance()
}

// routineOrchestrator is the orchestrator a routine worker runs for: its parent. A worker reporting to an orchestrator has
// no report target, since its reports go on the orchestrator's lane, so the parent is read directly.
func (s *Service) routineOrchestrator(ctx context.Context, worker domain.SessionRecord) (domain.SessionID, error) {
	if worker.ParentSessionID == "" {
		return "", nil
	}
	parent, found, err := s.store.GetSession(ctx, worker.ParentSessionID)
	if err != nil || !found || parent.Kind != domain.KindOrchestrator {
		return "", err
	}
	return parent.ID, nil
}

// stateForMode applies the mode's report states. A V2 orchestrator's workers report done, blocked or waiting:
// needs_input and stuck become blocked, and free-form text and checkpoints are refused. Everyone else, V1 included,
// keeps every state and has blocked read as needs_input. The scope matches the worker prompt and the worker guard:
// a worker reporting to no other worker, in a project with a live orchestrator.
func (s *Service) stateForMode(ctx context.Context, input CreateInput, worker domain.SessionRecord, target domain.SessionID) (CreateInput, error) {
	// A task the user started keeps V2 states even with no orchestrator running, as its prompt teaches.
	v2 := target == "" && s.mode != nil && s.mode(ctx).WithDefault() == domain.OrchestratorModeV2 &&
		worker.ProjectID != "" && (worker.StartedByUser || s.orchestrated != nil && s.orchestrated(ctx, worker.ProjectID))
	// It still reports the way it was taught under its manager before.
	reassigned := worker.ManagerSessionID != ""
	if input.WaitingFor != 0 {
		if (!v2 && !reassigned) || input.State != domain.ReportWaiting {
			return input, apierr.Invalid("REPORT_WAITING_FOR_INVALID", "--for goes only with --waiting, in Orchestrator V2", nil)
		}
		if input.WaitingFor < MinWaitingFor || input.WaitingFor > MaxWaitingFor {
			return input, apierr.Invalid("REPORT_WAITING_FOR_INVALID", "--for must be from 1m to 24h", nil)
		}
	}
	if !v2 {
		if input.State == domain.ReportBlocked {
			input.State = domain.ReportNeedsInput
		}
		return input, nil
	}
	state, refused := orchestratorv2.WorkerReportState(string(input.State))
	if refused != nil && reassigned {
		return input, nil
	}
	if refused != nil {
		return input, apierr.Invalid(refused.Code, refused.Message, nil)
	}
	input.State = domain.ReportState(state)
	return input, nil
}

func (s *Service) checkFollowUp(ctx context.Context, worker domain.SessionRecord, id string) error {
	reader, ok := s.store.(interface {
		GetOrchestratorFollowUp(context.Context, string) (domain.OrchestratorFollowUp, bool, error)
	})
	if !ok {
		return errors.New("report: follow-up reader is required")
	}
	f, found, err := reader.GetOrchestratorFollowUp(ctx, id)
	if err != nil {
		return err
	}
	if !found || f.ProjectID != worker.ProjectID || f.TargetSessionID != worker.ID || f.ForUser() {
		return apierr.Invalid("FOLLOW_UP_NOT_FOR_WORKER", "No follow-up with that id is about this worker", nil)
	}
	if f.Status != domain.FollowUpOpen {
		return apierr.Conflict("FOLLOW_UP_NOT_OPEN", "That follow-up already fired, timed out or was canceled; send the report without --follow-up", nil)
	}
	return nil
}
