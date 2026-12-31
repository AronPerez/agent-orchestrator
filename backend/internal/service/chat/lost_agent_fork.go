package chat

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// lostAgentWaits space the looks for a lost agent's host, which needs a moment
// to end after its agent crashes.
var lostAgentWaits = []time.Duration{250 * time.Millisecond, 750 * time.Millisecond, 2 * time.Second, 4 * time.Second, 8 * time.Second}

// lostAgentSettleLimit bounds closing what a lost agent left open.
const lostAgentSettleLimit = time.Minute

// watchForLostAgent has a controller report a dropped connection. It is set
// before the controller starts reading events.
func (s *Service) watchForLostAgent(c *Controller) {
	c.onConnectionLost = func() { s.lookForLostAgent(c) }
}

// lookForLostAgent looks, for a short time, for proof that the agent behind c's
// dropped connection is gone, and then closes what it left open. Without proof
// everything stays for a reconnect.
func (s *Service) lookForLostAgent(c *Controller) {
	if s.providerHostGone == nil {
		return
	}
	s.lostAgents.Add(1)
	go func() {
		defer s.lostAgents.Done()
		if c.reviewID != "" {
			s.awaitLostReviewer(c)
			return
		}
		if !s.awaitProof(c.sessionID, func(id domain.SessionID) bool {
			return s.providerHostGone(id) || (s.killedWithAgent != nil && s.killedWithAgent(id))
		}) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), lostAgentSettleLimit)
		defer cancel()
		if err := s.settleLostController(ctx, c); err != nil {
			s.log.Error("close the work of a lost agent", "session", c.sessionID, "error", err)
		}
	}()
}

// awaitProviderHostGone looks a few times for proof that id can start again.
func (s *Service) awaitProviderHostGone(id domain.SessionID) bool {
	return s.awaitProof(id, s.providerHostGone)
}

func (s *Service) awaitProof(id domain.SessionID, gone func(domain.SessionID) bool) bool {
	for _, wait := range s.lostAgentWaits {
		time.Sleep(wait)
		// A daemon shutting down leaves this to the next one's start check.
		if s.undelivered.closing.Load() {
			return false
		}
		if gone(id) {
			return true
		}
	}
	return false
}

// settleLostController is SettleLostAgent for the agent c was connected to. It
// does nothing once a resume, a stop or a handoff has taken the session on.
func (s *Service) settleLostController(ctx context.Context, c *Controller) error {
	gate := s.controllerGate(domain.SessionConversationOwner(c.sessionID))
	if err := gate.lock(ctx); err != nil {
		return err
	}
	defer gate.unlock()
	// The registry drops a controller once its stream ends; only another one
	// there means the session has moved on.
	s.mu.RLock()
	current := s.controllers[c.sessionID]
	s.mu.RUnlock()
	c.mu.Lock()
	taken := c.explicitClose || c.handoff != controllerHandoffNone
	c.mu.Unlock()
	if taken || (current != nil && current != c) {
		return nil
	}
	record, err := s.requireChatSession(ctx, c.sessionID)
	if err != nil || record.Metadata.ControllerGeneration != c.generation {
		return err
	}
	return s.SettleLostAgent(ctx, c.sessionID)
}

// SettleLostAgent closes what a session's gone agent left open, as any other
// unplanned stop does: the caller has proof that the agent and its host are
// gone. A queue kept for the session's next start stays.
func (s *Service) SettleLostAgent(ctx context.Context, id domain.SessionID) error {
	record, err := s.requireChatSession(ctx, id)
	if err != nil {
		return err
	}
	kept, err := s.queueAwaitsStart(ctx, record)
	if err != nil || kept {
		return err
	}
	conversation, err := s.store.ConversationForSession(ctx, id)
	if errors.Is(err, domain.ErrNoConversation) {
		return nil
	}
	if err != nil {
		return errors.Errorf("conversation for %s: %w", id, err)
	}
	_, err = s.store.CleanupOwnedControllerWork(ctx, id, conversation.ID, record.Metadata.ControllerGeneration, true, s.now())
	return err
}

// queueAwaitsStart reports that the session's next start takes its waiting
// messages: it sleeps, or it is moving to another account or agent release.
func (s *Service) queueAwaitsStart(ctx context.Context, record domain.SessionRecord) (bool, error) {
	if record.HibernatedAt != nil || s.isWaking(record.ID) || s.stoppedForLaunchChange(record.ID) ||
		(record.StaleBinary != nil && record.StaleBinary.SwitchFailedAt != nil) ||
		s.accountMoveAwaitingTarget(ctx, record.ID) {
		return true, nil
	}
	move, err := s.ownedVersionMove(ctx, record)
	if err != nil {
		return false, errors.Errorf("read version move of %s: %w", record.ID, err)
	}
	return move != nil, nil
}
