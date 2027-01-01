package chat

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// SetNativeHistoryLoadAttemptLimit shortens the per-attempt provider load bound
// for tests and returns a restore function.
func SetNativeHistoryLoadAttemptLimit(limit time.Duration) (restore func()) {
	previous := nativeHistoryLoadAttemptLimit
	nativeHistoryLoadAttemptLimit = limit
	return func() { nativeHistoryLoadAttemptLimit = previous }
}

// SetRenderMeasureTimeout shortens how long publishing waits for heights, for
// tests, and returns a restore function.
func SetRenderMeasureTimeout(timeout time.Duration) (restore func()) {
	previous := renderMeasureTimeout
	renderMeasureTimeout = timeout
	return func() { renderMeasureTimeout = previous }
}

// WaitRenderMeasures waits for the background measures PublishRender started.
func (s *Service) WaitRenderMeasures() { s.renderMeasures.Wait() }

// SetDeltaFlushInterval changes how long streamed deltas may wait to be batched
// for controllers started afterwards, and returns a restore function. Zero writes
// every delta on its own, the way the projector worked before batching.
func SetDeltaFlushInterval(interval time.Duration) (restore func()) {
	previous := deltaFlushInterval
	deltaFlushInterval = interval
	return func() { deltaFlushInterval = previous }
}

// DeltaRunMaxBytes is the most delta text one batched write carries.
const DeltaRunMaxBytes = deltaRunMaxBytes

// SetChatWakeLimit shortens one wake attempt for tests and returns a restore
// function.
func SetChatWakeLimit(limit time.Duration) (restore func()) {
	previous := chatWakeLimit
	chatWakeLimit = limit
	return func() { chatWakeLimit = previous }
}

func SetForcedHandoffInterruptLimit(limit time.Duration) (restore func()) {
	previous := forcedHandoffInterruptLimit
	forcedHandoffInterruptLimit = limit
	return func() { forcedHandoffInterruptLimit = previous }
}

func SetEndpointRefreshTimeout(timeout time.Duration) (restore func()) {
	previous := endpointRefreshTimeout
	endpointRefreshTimeout = timeout
	return func() { endpointRefreshTimeout = previous }
}

// ContinuedRequest and HasAttachments expose what a resumed request is read from.
var (
	ContinuedRequest = continuedRequest
	HasAttachments   = hasAttachments
)

// HeldQueueMayStay exposes the cold provider switch's read of whether the chat's
// queued messages wait on a failed turn and so go on with the chat.
func (s *Service) HeldQueueMayStay(ctx context.Context, conversationID string) (bool, error) {
	return s.heldQueueMayStay(ctx, conversationID)
}

// SetWriteSnapshotRefs overrides snapshot ref writing for tests and returns a restore function.
func SetWriteSnapshotRefs(fn func(context.Context, string, string, ...string) error) (restore func()) {
	previous := writeSnapshotRefs
	writeSnapshotRefs = fn
	return func() { writeSnapshotRefs = previous }
}

// SetPromptWakeRetryDelaysForTest shortens the waits between starts on a new prompt.
func SetPromptWakeRetryDelaysForTest(delays ...time.Duration) (restore func()) {
	previous := promptWakeRetryDelays
	promptWakeRetryDelays = delays
	return func() { promptWakeRetryDelays = previous }
}

// QueuedSwitchDeferred reports when the drain has reached the cleanup barrier.
func (c *Controller) QueuedSwitchDeferred() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queuedSwitchDeferred
}

// WaitForUndeliveredNotices waits for the notes a close set off.
func (s *Service) WaitForUndeliveredNotices() { s.undelivered.pending.Wait() }

// SetLostAgentCheck makes s look for a lost agent's host with these waits.
func (s *Service) SetLostAgentCheck(gone func(domain.SessionID) bool, waits ...time.Duration) {
	s.providerHostGone = gone
	s.lostAgentWaits = waits
}

// SetKilledWithAgent makes s ask killed whether a host was killed with its agent.
func (s *Service) SetKilledWithAgent(killed func(domain.SessionID) bool) { s.killedWithAgent = killed }

// WaitForLostAgentChecks waits for the looks a lost connection set off.
func (s *Service) WaitForLostAgentChecks() { s.lostAgents.Wait() }

// SetReviewerLookInterval spaces the looks for a reviewer not proven gone.
func (s *Service) SetReviewerLookInterval(every time.Duration) { s.reviewerLooks.every = every }

// LookForReviewer looks once for the reviewer of one generation.
func (s *Service) LookForReviewer(owner domain.ConversationOwner, generation string, proven bool) (done bool, err error) {
	look := &reviewerLook{generation: generation, proven: proven}
	return s.lookForReviewer(context.Background(), owner, providerHostID(StartConfig{Owner: owner}), look)
}

// StopReviewerLooks ends the looks that go on, so only a later event starts one.
func (s *Service) StopReviewerLooks() { s.reviewerLooks.stopAll(); s.reviewerLooks.running.Wait() }

// WaitForReviewerLooks waits until s looks for no reviewer any more.
func (s *Service) WaitForReviewerLooks() { s.reviewerLooks.running.Wait() }

// HoldProviderSwitch keeps a session's agent switches waiting until it is released.
func (s *Service) HoldProviderSwitch(id domain.SessionID) (release func(), err error) {
	return s.lockProviderSwitch(context.Background(), id)
}

// SetUserHold shortens how long one tool call may keep the user's message from the agent.
func (c *Controller) SetUserHold(limit time.Duration) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.userHold = limit
}
