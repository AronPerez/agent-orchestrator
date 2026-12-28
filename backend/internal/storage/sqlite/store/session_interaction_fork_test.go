package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestManagerMessageIsDirectionInV2AndNotOnTheWayBackToV1(t *testing.T) {
	ctx := context.Background()
	st, _, _ := conversationFixture(t)
	create := func(edit func(*domain.SessionRecord)) domain.SessionID {
		t.Helper()
		rec := sampleRecord("hist")
		rec.Kind = domain.KindWorker
		edit(&rec)
		created, err := st.CreateSession(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	manager := create(func(*domain.SessionRecord) {})
	peer := create(func(*domain.SessionRecord) {})
	ended := create(func(r *domain.SessionRecord) { r.IsTerminated = true })
	builder := create(func(r *domain.SessionRecord) { r.ParentSessionID = manager })
	orphan := create(func(r *domain.SessionRecord) { r.ParentSessionID = ended })
	// The same id on another computer is not this manager.
	remote := create(func(r *domain.SessionRecord) { r.ParentSessionID, r.ParentHostID = manager, "other-computer" })

	at := histClock
	send := func(mode domain.OrchestratorMode, target, sender domain.SessionID, counts bool) {
		t.Helper()
		if err := st.SetOrchestratorMode(ctx, mode, histClock); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Minute)
		if err := st.RecordSessionInteraction(ctx, target, string(sender), at); err != nil {
			t.Fatal(err)
		}
		got, _, err := st.GetSession(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		if got.Metadata.LatestInteractionAt.Equal(at) != counts {
			t.Fatalf("mode %s, %s to %s: interaction = %v, counts = %v", mode, sender, target, got.Metadata.LatestInteractionAt, counts)
		}
	}

	send(domain.OrchestratorModeV1, builder, manager, false)
	send(domain.OrchestratorModeV2, builder, manager, true)
	send(domain.OrchestratorModeV1, builder, manager, false)
	send(domain.OrchestratorModeV2, builder, peer, false)
	send(domain.OrchestratorModeV2, orphan, ended, false)
	send(domain.OrchestratorModeV2, remote, manager, false)

	change(t, st, builder, peer)
	send(domain.OrchestratorModeV2, builder, peer, true)
	send(domain.OrchestratorModeV2, builder, manager, false)
	send(domain.OrchestratorModeV1, builder, peer, false)
	change(t, st, remote, manager)
	send(domain.OrchestratorModeV2, remote, manager, true)
	orchestrator := create(func(r *domain.SessionRecord) { r.Kind = domain.KindOrchestrator })
	send(domain.OrchestratorModeV2, builder, orchestrator, true)
	send(domain.OrchestratorModeV1, builder, orchestrator, true)
}
