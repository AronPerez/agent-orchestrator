package session

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// killedHosts is a chat launcher after a hard kill: it cannot tell whether an agent still runs.
type killedHosts struct {
	sessionmanager.ChatLauncher
	attached bool
}

func (h *killedHosts) HasLiveChatController(domain.SessionID) bool { return h.attached }

func (*killedHosts) StartChat(context.Context, sessionmanager.ChatStart) (sessionmanager.ChatStarted, error) {
	return sessionmanager.ChatStarted{}, ports.ErrChatRecoveryInconclusive
}

type noAgents struct{}

func (noAgents) Agent(domain.AgentHarness) (ports.Agent, bool) { return nil, false }

// Once the check of a killed agent gives up, nobody can answer its question. Only a
// decision card still asks, because the ledger takes that answer.
func TestKilledChatStopsAskingOnceItsCheckGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st := sqlitetest.MustOpen(t)
		now := time.Now().UTC()
		folder := t.TempDir()
		if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Path: folder, RegisteredAt: now}); err != nil {
			t.Fatal(err)
		}
		add := func(kind domain.SessionKind, parent domain.SessionID, state domain.ActivityState, requestID string) domain.SessionID {
			t.Helper()
			rec := domain.SessionRecord{
				ProjectID: "mer", Kind: kind, ParentSessionID: parent, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
				Activity: domain.Activity{State: state, LastActivityAt: now}, CreatedAt: now, UpdatedAt: now,
				Metadata: domain.SessionMetadata{ProviderConversationID: "provider"},
			}
			if parent == "" {
				rec.Metadata.WorkspacePath, rec.Metadata.Branch = folder, "work"
			}
			rec, err := st.CreateSession(ctx, rec)
			if err != nil {
				t.Fatal(err)
			}
			if requestID == "" {
				return rec.ID
			}
			conversation, err := st.CreateConversation(ctx, "c-"+string(rec.ID), domain.ConversationScopeSession, "", rec.ID, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.UpsertActivity(ctx, conversation.ID, "", domain.ConversationActivity{
				ID: "ask-" + string(rec.ID), Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending,
				Summary: "Which one?", RequestID: requestID, ProviderItemID: "item",
			}, now); err != nil {
				t.Fatal(err)
			}
			return rec.ID
		}
		chat := add(domain.KindWorker, "", domain.ActivityWaitingInput, "question")
		parent := add(domain.KindWorker, "", domain.ActivityIdle, "")
		subagent := add(domain.KindSubagent, parent, domain.ActivityWaitingInput, "question")
		card := add(domain.KindWorker, "", domain.ActivityWaitingInput, domain.DecisionCardRequestID("dec_1"))

		hosts := &killedHosts{}
		manager := sessionmanager.New(sessionmanager.Deps{
			Store: st, Chat: hosts, Agents: noAgents{}, Lifecycle: lifecycle.New(st, nil), DataDir: t.TempDir(),
			Logger: slog.New(slog.DiscardHandler),
		})
		svc := &Service{store: st, manager: manager}
		check := func(readiness string, question domain.DisplayStatus) {
			t.Helper()
			for id, want := range map[domain.SessionID]domain.DisplayStatus{chat: question, parent: question, subagent: question, card: "Needs input"} {
				got, err := svc.Get(ctx, id)
				if err != nil || got.StatusReadiness != readiness || got.DisplayStatus != want {
					t.Errorf("%s = %s, %q, %v, want %s, %q", id, got.StatusReadiness, got.DisplayStatus, err, readiness, want)
				}
			}
		}

		if err := manager.ReconcileBackground(ctx); err != nil {
			t.Fatal(err)
		}
		check("checking", "Needs input")
		time.Sleep(5 * time.Minute) // The check gives up after a little over three.
		synctest.Wait()
		check("unavailable", "Idle")
		hosts.attached = true
		check("unavailable", "Needs input")
	})
}
