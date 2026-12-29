package push

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Orchestrator is a project's V2 orchestrator as the phone shows it; Look is its look token.
type Orchestrator struct {
	ID   string
	Name string
	Look string
}

// Orchestrators names the V2 orchestrator a notification belongs to. OrchestratorIdentity is false when V2 shows the project as a project.
type Orchestrators interface {
	OrchestratorMode(ctx context.Context) domain.OrchestratorMode
	GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error)
	// ActiveOrchestrator is the project's domain.ActiveOrchestrator.
	ActiveOrchestrator(ctx context.Context, projectID domain.ProjectID) (domain.SessionRecord, bool, error)
	OrchestratorIdentity(ctx context.Context, projectID domain.ProjectID) (Orchestrator, bool)
}

type orchestratorOwner struct {
	Orchestrator
	sessionID domain.SessionID
}

// orchestratorFor is the V2 orchestrator whose session raised the notification, or who gets the reports of the worker that did, or nil.
func orchestratorFor(ctx context.Context, src Orchestrators, rec domain.NotificationRecord) *orchestratorOwner {
	if src == nil || rec.SessionID == "" || src.OrchestratorMode(ctx).WithDefault() != domain.OrchestratorModeV2 {
		return nil
	}
	sess, found, err := src.GetSession(ctx, rec.SessionID)
	if err != nil || !found {
		return nil
	}
	owner := sess
	if sess.Kind != domain.KindOrchestrator {
		owner, found, err = reportReceiver(ctx, src, sess)
		if err != nil || !found || owner.Kind != domain.KindOrchestrator {
			return nil
		}
	}
	if owner.ProjectID == "" {
		return nil
	}
	identity, ok := src.OrchestratorIdentity(ctx, owner.ProjectID)
	if !ok || identity.Name == "" {
		return nil
	}
	return &orchestratorOwner{Orchestrator: identity, sessionID: owner.ID}
}

// reportReceiver is who gets the reports of worker now. A session that nobody started and that has no manager has none.
func reportReceiver(ctx context.Context, src Orchestrators, worker domain.SessionRecord) (domain.SessionRecord, bool, error) {
	if worker.ManagerSessionID == "" && worker.ParentSessionID == "" {
		return domain.SessionRecord{}, false, nil
	}
	var manager domain.SessionRecord
	var target domain.SessionID
	if id := worker.Manager(); id != "" {
		rec, found, err := src.GetSession(ctx, id)
		if err != nil {
			return domain.SessionRecord{}, false, err
		}
		manager, target = rec, domain.ReportTarget(worker, rec, found)
	}
	return domain.ReportReceiver(target, manager, manager.TakesReports(), worker.Kind == domain.KindSubagent, func() (domain.SessionRecord, bool, error) {
		return src.ActiveOrchestrator(ctx, worker.ProjectID)
	})
}

func (o *orchestratorOwner) apply(msg *Message) {
	msg.Data["orchestratorName"] = o.Name
	if o.Look != "" {
		msg.Data["orchestratorLook"] = o.Look
	}
	if o.ID != "" {
		msg.Data["orchestratorId"] = o.ID
	}
	msg.Data["ownerSessionId"] = string(o.sessionID)
	msg.MutableContent = true
}
