package chat

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// agentlessQueue guards what a person changes in a chat's queue while no agent
// runs. A new agent registers under mu, so it finds the change done.
// Lock order: mu, then s.mu or a controller's sendMu, never the other way. mu is
// never held while an agent starts or stops.
type agentlessQueue struct {
	mu            sync.Mutex
	personStopped time.Time // The last Stop a person pressed with no agent running.
}

type agentlessChange func(queue *agentlessQueue, conversationID string, harness domain.AgentHarness) (ran bool, err error)

func (q *agentlessQueue) notePersonStop(by domain.QueueStop, cutoff time.Time) {
	if by == domain.QueueStoppedByPerson {
		q.personStopped = cutoff
	}
}

func (s *Service) agentlessQueue(id domain.SessionID) *agentlessQueue {
	stored, _ := s.agentlessQueues.LoadOrStore(id, &agentlessQueue{})
	queue, _ := stored.(*agentlessQueue)
	return queue
}

// agentRuns reports an agent that can still send what waits. One that is going
// to sleep sends nothing more and never opens again.
func (s *Service) agentRuns(id domain.SessionID) bool {
	controller, err := s.Controller(id)
	if err != nil {
		return false
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.state != ports.ChatControllerStopped && controller.handoff != controllerHandoffHibernate
}

// withoutAgent runs change on the queue of a chat that takes messages, or keeps
// them, with no agent running: it sleeps, wakes, or was stopped for an update, a
// launch setting or an account move. Any other chat is left alone, with ran false.
func (s *Service) withoutAgent(ctx context.Context, id domain.SessionID, change agentlessChange) (ran bool, err error) {
	queue := s.agentlessQueue(id)
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if s.agentRuns(id) {
		return false, nil
	}
	// Read before the wake maps: a wake enters them before it clears the marker.
	record, err := s.requireChatSession(ctx, id)
	queues := record.HibernatedAt != nil || s.keepsQueueForStart(id) || s.accountMoveAwaitingTarget(ctx, id)
	if err != nil || !queues || record.IsTerminated || record.ProvisionState.IsProvisioning() {
		return false, err
	}
	conversation, err := s.store.ConversationForSession(ctx, id)
	if err != nil {
		return false, errors.Errorf("read conversation for %s: %w", id, err)
	}
	return change(queue, conversation.ID, record.Harness)
}

func (s *Service) keepsQueueForStart(id domain.SessionID) bool {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	return s.waking[id] > 0 || s.backgroundWakes[id] != nil || s.updateStops[id] || s.launchStops[id]
}

// queueWithoutAgent saves a message of a chat with no agent. While a wake starts
// one, past the sleep marker, that is done under mu: a Stop finds the message, and
// the wake sends or fails it. ErrNotProvisioning has it wait for the agent instead.
func (s *Service) queueWithoutAgent(ctx context.Context, record domain.SessionRecord, msg ports.ChatUserMessage, behindAccountMove, waking bool) (domain.ConversationTurn, error) {
	if !waking {
		return s.queueWithoutController(ctx, record, msg, behindAccountMove, false, false)
	}
	queue := s.agentlessQueue(record.ID)
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if s.agentRuns(record.ID) || !s.beginAppendWhileWaking(record.ID) {
		return domain.ConversationTurn{}, ErrNotProvisioning
	}
	defer s.finishAgentlessAppend(record.ID)
	return s.queueWithoutController(ctx, record, msg, false, true, false)
}

// awaitAgentlessSaves returns once what an ended wake let in is saved.
func (s *Service) awaitAgentlessSaves(id domain.SessionID) {
	queue := s.agentlessQueue(id)
	queue.mu.Lock()
	queue.mu.Unlock() //nolint:gocritic,staticcheck // Waiting for the lock is all it does.
}

// beginAppendWhileWaking counts a message being saved, as for a sleeping chat,
// unless no wake runs or messages are held back.
func (s *Service) beginAppendWhileWaking(id domain.SessionID) bool {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	if s.waking[id] == 0 || s.sendHolds[id] != nil {
		return false
	}
	s.hibernatedAppends[id]++
	return true
}

func (s *Service) finishAgentlessAppend(id domain.SessionID) {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	s.hibernatedAppends[id]--
	if s.hibernatedAppends[id] <= 0 {
		delete(s.hibernatedAppends, id)
	}
}

// startsWithoutAgent reports a wake past the sleep marker with no agent yet. A chat
// that shares its history with Claude Code has to read that history first.
func (s *Service) startsWithoutAgent(record domain.SessionRecord) bool {
	s.wakeMu.Lock()
	waking := s.waking[record.ID] > 0
	s.wakeMu.Unlock()
	return waking && record.HibernatedAt == nil && !sharesClaudeHistory(record) && !s.agentRuns(record.ID)
}

func sharesClaudeHistory(record domain.SessionRecord) bool {
	source := record.Metadata.ImportSource
	return record.Harness == domain.HarnessClaudeCode && source != nil &&
		record.Metadata.ProviderConversationID == cmp.Or(source.ResumeNativeID, source.NativeID)
}

// wakeStillSends reports a wake that has not sent the queue to its agent yet.
func (s *Service) wakeStillSends(id domain.SessionID) bool {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	wake := s.backgroundWakes[id]
	return wake != nil && (wake.drain || wake.draining)
}

// startSendsQueue reports a start to come that sends what waits. Opening a
// sleeping chat starts its agent too, but leaves a parked message in the queue.
func (s *Service) startSendsQueue(ctx context.Context, id domain.SessionID) bool {
	s.wakeMu.Lock()
	wake, stopped := s.backgroundWakes[id], s.updateStops[id] || s.launchStops[id]
	s.wakeMu.Unlock()
	if wake != nil {
		return s.wakeStillSends(id)
	}
	return stopped || s.accountMoveAwaitingTarget(ctx, id)
}

// stopWithoutAgent is a Stop for a chat no agent runs for.
func (s *Service) stopWithoutAgent(ctx context.Context, id domain.SessionID, turnID string) (ran bool, err error) {
	return s.withoutAgent(ctx, id, func(queue *agentlessQueue, conversationID string, harness domain.AgentHarness) (bool, error) {
		return s.stopWaiting(ctx, conversationID, harness, turnID, s.startSendsQueue(ctx, id), queue.notePersonStop)
	})
}

// stopTurn is Controller.InterruptTurn. Until a wake has sent the queue to its
// new agent, a Stop stops what waits, as it did before that agent ran.
func (s *Service) stopTurn(ctx context.Context, controller *Controller, turnID string) error {
	if s.wakeStillSends(controller.sessionID) {
		controller.sendMu.Lock()
		ran, err := false, error(nil)
		if s.wakeStillSends(controller.sessionID) && !controller.busy() {
			ran, err = s.stopWaiting(ctx, controller.conversation.ID, controller.harness, turnID, true, controller.notePersonStop)
		}
		controller.sendMu.Unlock()
		if ran || err != nil {
			return err
		}
	}
	return controller.InterruptTurn(ctx, turnID)
}

// stopWaiting stops the queue of a chat that runs no turn, as a Stop of a running
// turn does. ran is false when nothing waits, when no start sends it, or when the
// Stop is aimed at a running turn.
func (s *Service) stopWaiting(ctx context.Context, conversationID string, harness domain.AgentHarness, turnID string, sends bool, note func(domain.QueueStop, time.Time)) (ran bool, err error) {
	if turnID == "" {
		harness = ""
		_, err := s.store.NextQueuedTurn(ctx, conversationID)
		if errors.Is(err, domain.ErrNoQueuedTurn) {
			return false, nil
		} else if err != nil {
			return false, err
		}
	} else if target, err := stopTargetIn(ctx, s.store, conversationID, turnID); err != nil || target.State != domain.TurnStateQueued {
		return false, err
	}
	if !sends {
		return false, nil
	}
	by, cutoff := ports.QueueStopFromContext(ctx), s.now()
	if err := s.store.CancelQueuedTurns(ctx, conversationID, cutoff, cutoff, harness, by); err != nil {
		return false, err
	}
	note(by, cutoff)
	if turnID != "" {
		// A queued switch to another agent, and what waits behind it, stay.
		if target, err := s.store.TurnByID(ctx, turnID); err != nil || target.State == domain.TurnStateQueued {
			return false, errors.Join(err, ErrNoActiveTurn)
		}
	}
	return true, nil
}
