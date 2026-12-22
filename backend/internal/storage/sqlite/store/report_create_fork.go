package store

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

func reportCreateParams(rec domain.ReportRecord) gen.CreateReportParams {
	verification := reportVerificationToGen(rec.Verification)
	return gen.CreateReportParams{
		ID: rec.ID, SessionID: string(rec.SessionID), ProjectID: string(rec.ProjectID),
		State: string(rec.State), Note: rec.Note, Message: rec.Message,
		CreatedAt: rec.CreatedAt, AvailableAt: rec.AvailableAt,
		SettlementDeadline: nullTime(rec.SettlementDeadline), RepeatCount: rec.RepeatCount,
		VerificationState: verification.state, VerificationEvidence: verification.evidence,
		VerificationStartedAt: verification.startedAt, VerificationCompletedAt: verification.completedAt,
		VerificationWorkspaceRevision: verification.workspaceRevision, VerificationInteractionAt: verification.interactionAt,
		TargetSessionID: string(rec.TargetSessionID),
		DeliveryState:   string(rec.DeliveryState),
		FollowUpID:      rec.FollowUpID,

		WaitingOnSessionID: string(rec.WaitingOnSessionID),
	}
}

func createReportOutputsAndOutcome(ctx context.Context, q *gen.Queries, rec domain.ReportRecord, outcome domain.SessionContractOutcome) error {
	for i, output := range rec.Outputs {
		if err := q.CreateReportOutput(ctx, gen.CreateReportOutputParams{
			ReportID: rec.ID, Position: int64(i), Kind: string(output.Kind),
			Reference: output.Reference, Label: output.Label,
		}); err != nil {
			return err
		}
	}
	if outcome != domain.SessionContractOutcomeNone {
		if _, err := q.SetSessionContractOutcomeIfUnset(ctx, gen.SetSessionContractOutcomeIfUnsetParams{
			ContractOutcome: string(outcome), UpdatedAt: rec.CreatedAt, ID: rec.SessionID,
		}); err != nil {
			return err
		}
	}
	return nil
}
