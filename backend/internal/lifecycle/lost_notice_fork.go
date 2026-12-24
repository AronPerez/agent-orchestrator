package lifecycle

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A notice sent to a Chat session is only queued: the agent reads it when its
// turn starts. A crash, an exit, a failed wake or a Stop can close that turn
// first, while the record that the notice was sent stays, so it would never go
// out again. Every CI, merge-conflict, changes-requested, review comment and
// "pull request moved" notice is therefore owed until the delivery check shows
// it arrived.
//
// Quitting the app cancels waiting turns, and a cancelled turn is never sent
// again, so a notice waiting then stays unsent.

const (
	movedNoticeKeyPrefix = "moved:"
	// lostNoticeLimit is how many times one notice may be closed unread before
	// AO stops sending it for that fact.
	lostNoticeLimit = 3
	// movedResendWait is how long a "pull request moved" resend has to record
	// itself before it is tried again. Longer than the sender's own budget.
	movedResendWait = 5 * time.Minute
)

// owedNotice is one queued notice, kept with its PR's dedup state.
type owedNotice struct {
	Session domain.SessionID `json:"session"`
	// ClientID names the queued Chat message. It is empty once that message was
	// found lost and the notice waits to go again.
	ClientID string `json:"clientId,omitempty"`
	Fact     string `json:"fact"`
	Lost     int    `json:"lost,omitempty"`
	// Sig is a review comment notice's signature, which is recorded as seen only
	// once the notice arrived.
	Sig string `json:"sig,omitempty"`
}

// spent reports that every try is used up. The entry stays while its condition
// shows, so that the same fact does not go out again under new wording.
func (o owedNotice) spent() bool { return o.Lost >= lostNoticeLimit }

// noticeSpentLocked reports that key's fact has had its tries. Caller holds
// react.mu.
func (m *Manager) noticeSpentLocked(key, sig string) bool {
	owed, ok := m.react.owed[key]
	return ok && owed.spent() && owed.Fact == noticeFact(key, sig)
}

// PRMovedResender sends a "pull request moved" notice again and records it with
// TrackMovedNotice.
type PRMovedResender func(ctx context.Context, from, to domain.SessionID, pr domain.PullRequest)

// SetPRMovedResender late-binds the sender of "pull request moved" notices.
func (m *Manager) SetPRMovedResender(resend PRMovedResender) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prMovedResend = resend
}

// noticeLost reports that a turn closed without ever starting, the rule review
// comment notices follow. A cancelled turn was withdrawn and stays gone.
func noticeLost(turn domain.TurnState, started bool) bool {
	return !started && (turn == domain.TurnStateFailed || turn == domain.TurnStateInterrupted)
}

// noticeFact is what a notice is about, so that its tries are counted per
// failure: for CI the head commit and the failed checks, however their links
// and log tails read. Every other signature already is the fact.
func noticeFact(key, sig string) string {
	if !strings.HasPrefix(key, "ci:") {
		return nudgeSigTag(sig)
	}
	var checks []string
	for _, check := range strings.Split(sig, "\x01") {
		// ciFailureSignature writes each check's name and commit first.
		if field := strings.SplitN(check, "\x00", 3); len(field) == 3 {
			checks = append(checks, field[0]+"\x00"+field[1])
		}
	}
	slices.Sort(checks)
	return nudgeSigTag(strings.Join(checks, "\x01"))
}

// oweNoticeLocked records that session has key's notice queued. A new fact has
// its own count of losses. Caller holds react.mu.
func (m *Manager) oweNoticeLocked(key, sig string, session domain.SessionID, clientID string) {
	owed := owedNotice{Session: session, ClientID: clientID, Fact: noticeFact(key, sig)}
	if prev, ok := m.react.owed[key]; ok && prev.Fact == owed.Fact {
		owed.Lost = prev.Lost
	}
	m.react.owed[key] = owed
}

// chatNoticeOwed reports whether a PR nudge just accepted for id is one to
// follow up: a CI, merge-conflict or changes-requested nudge in a Chat session.
// A Chat review comment nudge is owed by sendChatReviewFeedback instead.
func (m *Manager) chatNoticeOwed(ctx context.Context, id domain.SessionID, prURL, key string) bool {
	target, ok := parseNudgeKey(key)
	if !ok || target.kind == "comment" || prURL == "" {
		return false
	}
	if _, ok := m.store.(reviewNoticeChatStore); !ok {
		return false
	}
	rec, found, err := m.store.GetSession(ctx, id)
	if err != nil || !found || domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat {
		return false
	}
	if target.kind == "review" {
		// Chat drops a replaced review before delivery, so following it up would
		// queue and drop it on every PR check.
		if stale, _, err := m.queuedReviewStale(ctx, target); err != nil || stale {
			return false
		}
	}
	return true
}

// OwesNotice reports whether a notice about prURL has not yet been seen to
// arrive, so the observer hands an unchanged PR to the lifecycle again.
func (m *Manager) OwesNotice(ctx context.Context, prURL string) bool {
	keys, err := m.owedKeys(ctx, prURL)
	if err != nil {
		slog.Default().WarnContext(ctx, "lifecycle: read owed PR notices", "pr", prURL, "err", err)
	}
	return len(keys) > 0
}

func (m *Manager) owedKeys(ctx context.Context, prURL string) ([]string, error) {
	m.react.mu.Lock()
	defer m.react.mu.Unlock()
	if prURL == "" {
		return nil, nil
	}
	if err := m.ensurePRLoadedLocked(ctx, prURL); err != nil {
		return nil, err
	}
	var keys []string
	for key, owed := range m.react.owed {
		if !owed.spent() && reactionKeyTargetsPR(key, prURL) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// settleOwedNotices reads back every notice owed for prURL. A delivered one is
// forgotten. A lost PR nudge forgets that it was sent, so the observation being
// applied sends it again if its condition still shows. A lost "pull request
// moved" notice is sent again while the PR is still another session's.
func (m *Manager) settleOwedNotices(ctx context.Context, prURL string) error {
	chat, ok := m.store.(reviewNoticeChatStore)
	if !ok || m.guard == nil {
		return nil
	}
	keys, err := m.owedKeys(ctx, prURL)
	if err != nil {
		return err
	}
	for _, key := range keys {
		resend, err := m.settleOwedNotice(ctx, chat, prURL, key)
		if err != nil {
			return err
		}
		// Outside every lock: the resender records the new message itself.
		if resend != nil {
			resend()
		}
	}
	return nil
}

func (m *Manager) settleOwedNotice(ctx context.Context, chat reviewNoticeChatStore, prURL, key string) (func(), error) {
	defer m.react.lockKey(key)()
	m.react.mu.Lock()
	owed, ok := m.react.owed[key]
	m.react.mu.Unlock()
	if ok && strings.HasPrefix(key, "comment:") {
		return nil, m.settleCommentNotice(ctx, chat, prURL, key, owed)
	}
	from, moved := strings.CutPrefix(key, movedNoticeKeyPrefix+prURL+":")
	// A lost PR nudge waits for the observation to build it again.
	if !ok || (owed.ClientID == "" && !moved) {
		return nil, nil
	}
	var pr domain.PullRequest
	gone := false // nobody left to tell
	if moved {
		var exited bool
		var err error
		pr, gone, exited, err = m.movedFrom(ctx, prURL, domain.SessionID(from))
		// An exited agent cannot be sent to; look again once it is back.
		if err != nil || (!gone && exited) {
			return nil, err
		}
	}
	fate := owedDone
	switch {
	case gone:
	case owed.ClientID == "":
		// The last resend never recorded itself. Once it has had time to, that
		// try is spent too.
		if m.movedSending(key) {
			return nil, nil
		}
		fate = owedLost
	default:
		var err error
		if fate, err = readOwedFate(ctx, chat, owed); err != nil || fate == owedWaits {
			return nil, err
		}
	}

	m.mu.Lock()
	send := m.prMovedResend
	m.mu.Unlock()
	m.react.mu.Lock()
	defer m.react.mu.Unlock()
	if fate == owedLost {
		owed.ClientID, owed.Lost = "", owed.Lost+1
		m.react.owed[key] = owed
		if owed.spent() {
			slog.Default().WarnContext(ctx, "lifecycle: notice gave up; the agent never read it", "session", owed.Session, "pr", prURL, "attempts", owed.Lost)
		}
	}
	var resend func()
	switch {
	case fate == owedDone, moved && owed.spent():
		// The signature stays seen, so a delivered notice is not repeated.
		delete(m.react.owed, key)
	case !moved:
		delete(m.react.seen, key)
	case send != nil:
		m.react.movedSent[key] = m.clock()
		to := pr.SessionID
		resend = func() { send(ctx, domain.SessionID(from), to, pr) }
	}
	return resend, m.persistPRSignaturesLocked(ctx, prURL)
}

// settleCommentNotice is settleOwedNotice for a review comment notice. Its tries
// are the sends the comment relay already counts, and it is seen only once it
// arrived, so a session since moved to its terminal is not told again. Caller
// holds key's send lock.
func (m *Manager) settleCommentNotice(ctx context.Context, chat reviewNoticeChatStore, prURL, key string, owed owedNotice) error {
	fate := owedLost
	if owed.ClientID != "" {
		var err error
		if fate, err = readOwedFate(ctx, chat, owed); err != nil || fate == owedWaits {
			return err
		}
	}
	m.react.mu.Lock()
	defer m.react.mu.Unlock()
	switch attempts := m.react.attempts[key]; {
	case fate == owedDone:
		m.react.seen[key] = owed.Sig
		delete(m.react.owed, key)
	case attempts >= reviewMaxNudge:
		slog.Default().WarnContext(ctx, "lifecycle: notice gave up; the agent never read it", "session", owed.Session, "pr", prURL, "attempts", attempts)
		delete(m.react.owed, key)
	case owed.ClientID != "":
		// Waits for the observation to build it again, or to drop it.
		owed.ClientID = ""
		m.react.owed[key] = owed
	default:
		return nil
	}
	return m.persistPRSignaturesLocked(ctx, prURL)
}

// movedSending reports that key's resend may still be on its way.
func (m *Manager) movedSending(key string) bool {
	m.react.mu.Lock()
	defer m.react.mu.Unlock()
	return m.clock().Sub(m.react.movedSent[key]) < movedResendWait
}

// movedFrom reads what a "pull request moved" notice to from depends on: the
// PR's row, whether there is still anyone to tell, and whether their agent has
// exited.
func (m *Manager) movedFrom(ctx context.Context, prURL string, from domain.SessionID) (pr domain.PullRequest, gone, exited bool, err error) {
	pr, found, err := m.store.GetPR(ctx, prURL)
	if err != nil {
		return pr, false, false, err
	}
	rec, live, err := m.store.GetSession(ctx, from)
	if err != nil {
		return pr, false, false, err
	}
	gone = !found || pr.SessionID == from || !live || rec.IsTerminated
	return pr, gone, rec.Activity.State == domain.ActivityExited, nil
}

// owedFate is what a queued notice's Chat turn says to do with its record.
type owedFate int

const (
	owedWaits owedFate = iota // look again later
	owedDone                  // delivered or moot: forget it
	owedLost                  // never reached the agent
)

func readOwedFate(ctx context.Context, chat reviewNoticeChatStore, owed owedNotice) (owedFate, error) {
	turn, _, started, found, err := chat.ReviewNoticeChatDelivery(ctx, owed.Session, owed.ClientID)
	// Not found may be a message still waiting for a controller handoff.
	if err != nil || !found || turn == domain.TurnStateQueued {
		return owedWaits, err
	}
	if !noticeLost(turn, started) {
		return owedDone, nil
	}
	return owedLost, nil
}

// ensurePRLoadedLocked merges prURL's stored dedup state on first use. Caller
// holds react.mu.
func (m *Manager) ensurePRLoadedLocked(ctx context.Context, prURL string) error {
	if m.react.loaded[prURL] {
		return nil
	}
	if err := m.loadPRSignaturesLocked(ctx, prURL); err != nil {
		return err
	}
	m.react.loaded[prURL] = true
	return nil
}

// pruneOwed drops the lost PR nudges whose condition prURL no longer shows.
// keep is the merge-conflict key while the provider has not cleared it.
func (m *Manager) pruneOwed(ctx context.Context, prURL string, nudges []pendingNudge, keep string) error {
	built := map[string]bool{keep: true}
	for _, n := range nudges {
		built[n.key] = true
	}
	m.react.mu.Lock()
	defer m.react.mu.Unlock()
	pruned := false
	for key, owed := range m.react.owed {
		if owed.ClientID == "" && !built[key] && reactionKeyTargetsPR(key, prURL) && !strings.HasPrefix(key, movedNoticeKeyPrefix) {
			delete(m.react.owed, key)
			pruned = true
		}
	}
	if !pruned {
		return nil
	}
	return m.persistPRSignaturesLocked(ctx, prURL)
}

// TrackMovedNotice records a sent "pull request moved" notice to from about
// prURL, now to's. clientID names the message queued in from's Chat. It is empty
// for a send that cannot be read back, such as a paste: nothing is owed then.
func (m *Manager) TrackMovedNotice(ctx context.Context, prURL string, from, to domain.SessionID, clientID string) error {
	key := movedNoticeKeyPrefix + prURL + ":" + string(from)
	defer m.react.lockKey(key)()
	m.react.mu.Lock()
	defer m.react.mu.Unlock()
	if err := m.ensurePRLoadedLocked(ctx, prURL); err != nil {
		return err
	}
	if clientID != "" {
		m.oweNoticeLocked(key, string(to), from, clientID)
	} else if _, owed := m.react.owed[key]; owed {
		delete(m.react.owed, key)
	} else {
		return nil
	}
	return m.persistPRSignaturesLocked(ctx, prURL)
}
