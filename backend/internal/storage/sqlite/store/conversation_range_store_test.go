package store_test

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A client that holds the history reads only the rows after its floor.
func TestConversationSnapshotRangeReadsOnlyTheTail(t *testing.T) {
	s, session, conversation := conversationFixture(t)
	ctx := context.Background()
	for i, turnID := range []string{"turn-1", "turn-2", "turn-3"} {
		seedToolTurn(t, s, conversation, session, turnID, 2, histClock.Add(time.Duration(i)*time.Second))
	}
	whole, err := s.LoadConversationSnapshotPage(ctx, conversation, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if whole.AfterSequence != 0 {
		t.Fatalf("whole page echoes afterSequence %d", whole.AfterSequence)
	}
	floor := whole.Messages[4].Sequence - 1 // turn-3 prompt

	tail, err := s.LoadConversationSnapshotRange(ctx, conversation, 0, floor, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(tail.Messages); !reflect.DeepEqual(got, []string{"turn-3 prompt", "turn-3 reply"}) {
		t.Fatalf("tail messages = %v", got)
	}
	if len(tail.Activities) != 2 || tail.HasMoreBefore || tail.AfterSequence != floor ||
		!reflect.DeepEqual(turnIDs(tail.Turns), []string{"turn-3"}) {
		t.Fatalf("tail activities=%d hasMore=%v after=%d turns=%v", len(tail.Activities), tail.HasMoreBefore, tail.AfterSequence, turnIDs(tail.Turns))
	}

	// More rows than the limit after the floor: hasMoreBefore reports the gap.
	gap, err := s.LoadConversationSnapshotRange(ctx, conversation, 0, whole.Messages[0].Sequence, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !gap.HasMoreBefore || gap.OldestSequence <= whole.Messages[0].Sequence {
		t.Fatalf("gap cursor = (%d, %v), want a gap above %d", gap.OldestSequence, gap.HasMoreBefore, whole.Messages[0].Sequence)
	}

	// One row: what a client reads to show the whole output of one activity.
	activity := tail.Activities[0]
	one, err := s.LoadConversationSnapshotRange(ctx, conversation, activity.Sequence+1, activity.Sequence-1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Activities) != 1 || one.Activities[0].ID != activity.ID || len(one.Messages) != 0 {
		t.Fatalf("one-row read = %d activities, %d messages", len(one.Activities), len(one.Messages))
	}
	if len(one.Turns) != 1 || !one.Turns[0].HasEventPrompt || one.Turns[0].HasHumanPrompt {
		t.Fatalf("activity-only page lost its off-page automation prompt: %+v", one.Turns)
	}
}

// A page that stops short of an open question still carries it, so a client
// reading a short tail knows what the chat waits on; an answered one stays out.
func TestConversationSnapshotPageCarriesOlderOpenQuestions(t *testing.T) {
	s, session, conversation := conversationFixture(t)
	ctx := context.Background()
	at := histClock
	created, err := s.AppendUserMessage(ctx, conversation, session, "gen-1", domain.ConversationMessage{
		ID: "ask-prompt", Text: "ask prompt", Origin: domain.MessageOriginAutomation,
	}, "turn-ask", at)
	if err != nil || !created {
		t.Fatalf("append prompt: created=%v err=%v", created, err)
	}
	if err := s.BindTurnToProvider(ctx, "turn-ask", "provider-turn-ask", at); err != nil {
		t.Fatal(err)
	}
	for _, question := range []domain.ConversationActivity{
		{ID: "answered", Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusCompleted, Summary: "Which one?", RequestID: "ao-ask-1"},
		{ID: "open", Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending, Summary: "Which library?", RequestID: "ao-ask-2"},
	} {
		if err := s.UpsertActivity(ctx, conversation, "provider-turn-ask", question, at); err != nil {
			t.Fatalf("question %s: %v", question.ID, err)
		}
	}
	if err := s.SettleTurn(ctx, conversation, "provider-turn-ask", domain.TurnStateCompleted, "", at); err != nil {
		t.Fatal(err)
	}
	for i, turnID := range []string{"turn-1", "turn-2", "turn-3"} {
		seedToolTurn(t, s, conversation, session, turnID, 1, at.Add(time.Duration(i+1)*time.Second))
	}

	tail, err := s.LoadConversationSnapshotPage(ctx, conversation, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !tail.HasMoreBefore || len(tail.OpenQuestions) != 1 || tail.OpenQuestions[0].ID != "open" || tail.OpenQuestions[0].Summary != "Which library?" {
		t.Fatalf("tail hasMore=%v openQuestions=%+v, want the open question", tail.HasMoreBefore, tail.OpenQuestions)
	}

	whole, err := s.LoadConversationSnapshotPage(ctx, conversation, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if whole.HasMoreBefore || len(whole.OpenQuestions) != 0 {
		t.Fatalf("whole page hasMore=%v openQuestions=%d, want the question on the page itself", whole.HasMoreBefore, len(whole.OpenQuestions))
	}

	if _, err := s.RollbackTurns(ctx, conversation, "turn-ask", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for i, turnID := range []string{"turn-4", "turn-5", "turn-6"} {
		seedToolTurn(t, s, conversation, session, turnID, 1, at.Add(time.Duration(i+2)*time.Minute))
	}
	rolledBack, err := s.LoadConversationSnapshotPage(ctx, conversation, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !rolledBack.HasMoreBefore || len(rolledBack.OpenQuestions) != 0 {
		t.Fatalf("after rollback hasMore=%v openQuestions=%+v, want no rolled-back question", rolledBack.HasMoreBefore, rolledBack.OpenQuestions)
	}
}

func TestProviderEventPayloadRetention(t *testing.T) {
	s, _, _, path := guardedConversationFixture(t)
	ctx := context.Background()
	raw, err := sql.Open("sqlite", "file:"+path)
	mustNoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	cutoff := histClock
	old := cutoff.Add(-time.Second)
	recent := cutoff.Add(time.Second)
	const payload = `{"kind":"message.delta","text":"raw provider detail"}`

	tests := []struct {
		name       string
		ended      time.Time
		received   time.Time
		state      string
		wantPruned bool
	}{
		{name: "live", received: old},
		{name: "hibernated", received: old, state: "hibernated"},
		{name: "ended-before-cutoff", ended: old, received: old, wantPruned: true},
		{name: "ended-at-cutoff", ended: cutoff, received: old, wantPruned: true},
		{name: "ended-after-cutoff", ended: recent, received: old},
		{name: "late-event-after-end", ended: old, received: recent},
		{name: "missing-end", received: old, state: "ended"},
		{name: "shutdown-saved", ended: old, received: old, state: "restore-marker"},
		{name: "unsettled-worktree", ended: old, received: old, state: "unsettled-worktree"},
		{name: "auth-repair-old", ended: old, received: old, state: "auth"},
		{name: "auth-repair-recent", ended: recent, received: old, state: "auth"},
		{name: "queued-work", ended: old, received: old, state: "queued"},
		{name: "uncertain-branch", ended: old, received: old, state: "branch"},
		{name: "shared-project-branch", ended: old, received: old, state: "project"},
		{name: "kept-review-old", ended: old, received: old, state: "review"},
		{name: "kept-review-recent", ended: recent, received: old, state: "review"},
		{name: "archived-review", ended: old, received: old, state: "archived-review", wantPruned: true},
	}
	for _, tt := range tests {
		rec := sampleRecord("hist")
		rec.Mode = domain.SessionModeChat
		rec.CreatedAt, rec.UpdatedAt = old.Add(-time.Hour), old.Add(-time.Hour)
		session, err := s.CreateSession(ctx, rec)
		mustNoError(t, err)
		scope := domain.ConversationScopeSession
		if tt.state == "project" {
			scope = domain.ConversationScopeProject
		}
		conversation, err := s.CreateConversation(ctx, tt.name, scope, session.ProjectID, session.ID, rec.CreatedAt)
		mustNoError(t, err)
		mustNoError(t, s.ClaimChatControllerGeneration(ctx, session.ID, "retention-generation"))
		project := func(context.Context) error { return nil }
		if tt.state == "review" || tt.state == "archived-review" {
			review := domain.Review{ID: tt.name, SessionID: session.ID, ProjectID: session.ProjectID,
				Harness: domain.ReviewerCodex, CreatedAt: rec.CreatedAt, UpdatedAt: rec.CreatedAt}
			mustNoError(t, s.UpsertReview(ctx, review))
			conversation, err = s.CreateReviewConversation(ctx, tt.name+"-conversation", review.ID, session.ProjectID, session.ID, rec.CreatedAt)
			mustNoError(t, err)
			claimed, err := s.ClaimReviewChatController(ctx, review.ID, "native-review", "review-generation", rec.CreatedAt)
			if err != nil || !claimed {
				t.Fatalf("%s: claim reviewer = %v, %v", tt.name, claimed, err)
			}
			applied, err := s.ProjectReviewProviderEvent(ctx, conversation.ID, session.ID, review.ID,
				"review-generation", tt.name, "message.delta", payload, tt.received, project)
			if err != nil || !applied {
				t.Fatalf("%s: project reviewer event = %v, %v", tt.name, applied, err)
			}
			if tt.state == "archived-review" {
				mustNoError(t, s.ArchiveReviewsBySession(ctx, session.ID, tt.ended))
			}
		} else {
			applied, err := s.ProjectProviderEvent(ctx, conversation.ID, session.ID, "retention-generation",
				tt.name, "message.delta", payload, tt.received, project)
			if err != nil || !applied {
				t.Fatalf("%s: project event = %v, %v", tt.name, applied, err)
			}
		}
		switch tt.state {
		case "auth":
			mustNoError(t, s.RecordAccount(ctx, conversation.ID, domain.ConversationAccount{ReauthRequiredAt: &old}, old))
		case "queued":
			queued, err := s.AppendUserMessage(ctx, conversation.ID, session.ID, "retention-generation",
				domain.ConversationMessage{ID: "retention-prompt", Text: "pending work", Origin: domain.MessageOriginHuman}, "retention-turn", old)
			if err != nil || !queued {
				t.Fatalf("queue turn = %v, %v", queued, err)
			}
		case "branch":
			_, err := raw.ExecContext(ctx, "UPDATE conversation_branches SET session_id = NULL WHERE id = ?", conversation.ActiveBranchID)
			mustNoError(t, err)
		case "restore-marker", "unsettled-worktree":
			state := "removed"
			if tt.state == "unsettled-worktree" {
				state = "unavailable"
			}
			mustNoError(t, s.UpsertSessionWorktree(ctx, domain.SessionWorktreeRecord{
				SessionID: session.ID, RepoName: domain.RootWorkspaceRepoName, State: state,
			}))
		case "hibernated":
			_, err := raw.ExecContext(ctx, "UPDATE sessions SET hibernated_at = ? WHERE id = ?", old, session.ID)
			mustNoError(t, err)
		}
		if !tt.ended.IsZero() || tt.state == "ended" {
			live, _, err := s.GetSession(ctx, session.ID)
			mustNoError(t, err)
			live.IsTerminated = true
			live.Activity.State = domain.ActivityExited
			mustNoError(t, s.UpdateSession(ctx, live))
			var ended any
			if !tt.ended.IsZero() {
				ended = tt.ended.Format(time.DateTime)
			}
			_, err = raw.ExecContext(ctx, "UPDATE sessions SET terminated_at = ? WHERE id = ?", ended, session.ID)
			mustNoError(t, err)
		}
	}

	head, err := s.ProviderEventRetentionHead(ctx)
	mustNoError(t, err)
	cursor, n, err := s.PruneProviderEventPayloads(ctx, cutoff, 0, head, 2)
	if err != nil || cursor <= 0 || n != 0 {
		t.Fatalf("protected first batch = cursor %d, pruned %d, err %v", cursor, n, err)
	}
	total := int64(0)
	for range len(tests) {
		next, n, err := s.PruneProviderEventPayloads(ctx, cutoff, cursor, head, 2)
		mustNoError(t, err)
		if n > 2 || (next != 0 && next <= cursor) {
			t.Fatalf("batch at %d = cursor %d, pruned %d", cursor, next, n)
		}
		total += n
		cursor = next
		if cursor == 0 {
			break
		}
	}
	if cursor != 0 || total != 3 {
		t.Errorf("sweep = cursor %d, pruned %d, want 0 and 3", cursor, total)
	}
	for _, tt := range tests {
		want := payload
		if tt.wantPruned {
			want = "null"
		}
		var got string
		err := raw.QueryRowContext(ctx, "SELECT payload_json FROM conversation_provider_events WHERE provider_event_id = ?", tt.name).Scan(&got)
		if err != nil || got != want {
			t.Errorf("%s: payload = %s, err %v, want %s", tt.name, got, err, want)
		}
	}
}
