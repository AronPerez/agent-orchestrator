// Package prwatch tells a session when a pull request it watches merges or
// closes, once, and falls back to the project's orchestrator when the
// watching session has ended.
package prwatch

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// Store is the durable boundary the service needs.
type Store interface {
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	ListSessions(context.Context, domain.ProjectID) ([]domain.SessionRecord, error)
	GetPR(context.Context, string) (domain.PullRequest, bool, error)
	ListProjectPRURLsByNumber(context.Context, domain.ProjectID, int) ([]string, error)
	UpsertPendingPRWatch(context.Context, domain.PRWatch) (domain.PRWatch, error)
	GetPRWatch(context.Context, string) (domain.PRWatch, bool, error)
	ListPRWatchesBySession(context.Context, domain.SessionID, bool) ([]domain.PRWatch, error)
	DeletePendingPRWatch(context.Context, domain.SessionID, string) (bool, error)
	ListPendingPRWatches(context.Context) ([]domain.PRWatch, error)
	ListPendingPRWatchIDsByURL(context.Context, string) ([]string, error)
	FirePRWatch(context.Context, string, domain.PRWatchOutcome, time.Time) (bool, error)
	ListUndeliveredPRWatches(context.Context) ([]domain.PRWatch, error)
	FinishPRWatchDelivery(context.Context, string, domain.PRWatchDelivery, domain.SessionID, bool, time.Time) (bool, error)
}

// Nudger sends an Orchestrator message into a session. A repeated key is the
// same message. sent is false with a nil error when the session cannot take a
// message right now.
type Nudger interface {
	NudgeSession(ctx context.Context, id domain.SessionID, key, message string) (sent bool, err error)
}

// Deps configures the service.
type Deps struct {
	Store     Store
	Nudger    Nudger
	Held      func(context.Context, domain.SessionID) (bool, error)
	HeldLimit time.Duration
	Now       func() time.Time
	NewID     func() string
	Interval  time.Duration
	Log       *slog.Logger
}

// Service sets, fires and delivers pull request watches.
type Service struct {
	store     Store
	nudger    Nudger
	held      func(context.Context, domain.SessionID) (bool, error)
	heldLimit time.Duration
	now       func() time.Time
	newID     func() string
	interval  time.Duration
	log       *slog.Logger
	wake      chan struct{}
	mu        sync.Mutex
	heldSince map[string]time.Time
	kept      map[string]bool
}

// New builds an idle service; Start runs its sweep.
func New(d Deps) *Service {
	if d.Held == nil {
		d.Held = func(context.Context, domain.SessionID) (bool, error) { return false, nil }
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = func() string { return "prw_" + uuid.NewString() }
	}
	if d.Interval <= 0 {
		d.Interval = time.Minute
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Service{
		store: d.Store, nudger: d.Nudger, held: d.Held, heldLimit: d.HeldLimit, now: d.Now, newID: d.NewID,
		interval: d.Interval, log: d.Log, wake: make(chan struct{}, 1), heldSince: make(map[string]time.Time), kept: make(map[string]bool),
	}
}

// PRState is a pull request's state when a watch is set.
type PRState string

// States a pull request can be in when a watch is set.
const (
	PROpen   PRState = "open"
	PRMerged PRState = "merged"
	PRClosed PRState = "closed"
)

// WatchResult is what setting a watch did. Watch is nil when the pull request
// had already merged or closed.
type WatchResult struct {
	Watch    *domain.PRWatch
	PR       domain.PullRequest
	State    PRState
	Replaced bool
}

// Watch sets a watch for session on the pull request ref, a URL or a number in
// the session's project.
func (s *Service) Watch(ctx context.Context, session domain.SessionID, ref, say string) (WatchResult, error) {
	say = strings.TrimSpace(say)
	if say == "" {
		return WatchResult{}, apierr.Invalid("PR_WATCH_SAY_REQUIRED", "say is required: the text to send when the pull request merges or closes", nil)
	}
	if len(say) > domain.MaxPRWatchSayBytes {
		return WatchResult{}, apierr.Invalid("PR_WATCH_SAY_TOO_LONG", fmt.Sprintf("say must be at most %d bytes", domain.MaxPRWatchSayBytes), nil)
	}
	rec, err := s.liveSession(ctx, session)
	if err != nil {
		return WatchResult{}, err
	}
	prURL, err := s.resolve(ctx, rec, ref)
	if err != nil {
		return WatchResult{}, err
	}
	pr, found, err := s.store.GetPR(ctx, prURL)
	if err != nil {
		return WatchResult{}, err
	}
	if !found {
		return WatchResult{}, notTracked(prURL, "no session owns it")
	}
	switch {
	case pr.Merged:
		return WatchResult{PR: pr, State: PRMerged}, nil
	case pr.Closed:
		return WatchResult{PR: pr, State: PRClosed}, nil
	}
	if live, err := s.ownerLive(ctx, pr); err != nil {
		return WatchResult{}, err
	} else if !live {
		return WatchResult{}, notTracked(pr.URL, fmt.Sprintf("the session that owned it, %s, has ended", pr.SessionID))
	}
	now := s.now().UTC()
	id := s.newID()
	watch, err := s.store.UpsertPendingPRWatch(ctx, domain.PRWatch{
		ID: id, SessionID: rec.ID, ProjectID: rec.ProjectID, SessionName: rec.DisplayName,
		PRURL: pr.URL, PRNumber: pr.Number, Say: say, CreatedAt: now, ExpiresAt: now.Add(domain.PRWatchTTL),
	})
	if err != nil {
		return WatchResult{}, err
	}
	return WatchResult{Watch: &watch, PR: pr, State: PROpen, Replaced: watch.ID != id}, nil
}

// List returns the session's watches: pending ones, and fired ones when all is set.
func (s *Service) List(ctx context.Context, session domain.SessionID, all bool) ([]domain.PRWatch, error) {
	if _, found, err := s.store.GetSession(ctx, session); err != nil {
		return nil, err
	} else if !found {
		return nil, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	return s.store.ListPRWatchesBySession(ctx, session, all)
}

// Remove deletes one of the session's watches that has not fired.
func (s *Service) Remove(ctx context.Context, session domain.SessionID, id string) error {
	removed, err := s.store.DeletePendingPRWatch(ctx, session, id)
	if err != nil || removed {
		return err
	}
	watch, found, err := s.store.GetPRWatch(ctx, id)
	if err != nil {
		return err
	}
	if found && watch.SessionID == session {
		return apierr.Conflict("PR_WATCH_FIRED", "That watch has already fired", nil)
	}
	return apierr.NotFound("PR_WATCH_NOT_FOUND", "This session has no watch with that id")
}

// PRSettled fires every pending watch on prURL. Delivery runs in the background.
func (s *Service) PRSettled(ctx context.Context, prURL string, merged bool) {
	if s == nil {
		return
	}
	ids, err := s.store.ListPendingPRWatchIDsByURL(ctx, prURL)
	if err != nil {
		s.log.Warn("pr watch: list watches of settled pull request", "pr", prURL, "err", err)
		return
	}
	outcome := domain.PRWatchClosed
	if merged {
		outcome = domain.PRWatchMerged
	}
	fired := false
	for _, id := range ids {
		ok, err := s.store.FirePRWatch(ctx, id, outcome, s.now())
		if err != nil {
			s.log.Warn("pr watch: fire", "watch", id, "pr", prURL, "err", err)
			continue
		}
		fired = fired || ok
	}
	if fired {
		s.Wake()
	}
}

// Wake asks the background loop to run now.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Start runs the sweep until ctx ends and returns its completion signal.
func (s *Service) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			if _, err := s.RunDue(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("pr watch: sweep failed", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-s.wake:
			}
		}
	}()
	return done
}

// RunDue fires the watches that are due, then tries every owed delivery once.
// It returns how many deliveries are still owed.
func (s *Service) RunDue(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fireDue(ctx); err != nil {
		return 0, err
	}
	owed, err := s.store.ListUndeliveredPRWatches(ctx)
	if err != nil {
		return 0, err
	}
	pending := 0
	for _, w := range owed {
		if !s.deliver(ctx, w) {
			pending++
		}
	}
	return pending, nil
}

func (s *Service) fireDue(ctx context.Context) error {
	watches, err := s.store.ListPendingPRWatches(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	for _, w := range watches {
		outcome, err := s.dueOutcome(ctx, w, now)
		if err != nil {
			s.log.Warn("pr watch: check", "watch", w.ID, "pr", w.PRURL, "err", err)
			continue
		}
		if outcome == "" {
			continue
		}
		if _, err := s.store.FirePRWatch(ctx, w.ID, outcome, now); err != nil {
			s.log.Warn("pr watch: fire", "watch", w.ID, "pr", w.PRURL, "err", err)
		}
	}
	return nil
}

func (s *Service) dueOutcome(ctx context.Context, w domain.PRWatch, now time.Time) (domain.PRWatchOutcome, error) {
	pr, found, err := s.store.GetPR(ctx, w.PRURL)
	if err != nil {
		return "", err
	}
	switch {
	case found && pr.Merged:
		return domain.PRWatchMerged, nil
	case found && pr.Closed:
		return domain.PRWatchClosed, nil
	case !now.Before(w.ExpiresAt):
		return domain.PRWatchExpired, nil
	case !found:
		return domain.PRWatchUntracked, nil
	}
	if live, err := s.ownerLive(ctx, pr); err != nil || live {
		return "", err
	}
	return domain.PRWatchUntracked, nil
}

func (s *Service) ownerLive(ctx context.Context, pr domain.PullRequest) (bool, error) {
	owner, found, err := s.store.GetSession(ctx, pr.SessionID)
	return found && !owner.IsTerminated, err
}

// deliver reports whether the watch no longer owes a delivery.
func (s *Service) deliver(ctx context.Context, w domain.PRWatch) bool {
	// Asked before the read: an operation that ends in between has saved the session's new state.
	held, heldErr := s.held(ctx, w.SessionID)
	watcher, found, err := s.store.GetSession(ctx, w.SessionID)
	if err != nil {
		s.log.Warn("pr watch: load watcher", "watch", w.ID, "err", err)
		return false
	}
	if found && !ended(watcher) {
		delete(s.heldSince, w.ID)
		sent, err := s.nudger.NudgeSession(ctx, watcher.ID, w.DeliveryKey(), Message(w, false))
		if sent {
			return s.finish(ctx, w, domain.PRWatchDeliverySent, watcher.ID, false)
		}
		if err != nil {
			s.log.Warn("pr watch: send to watcher", "watch", w.ID, "session", watcher.ID, "err", err)
		}
		return false
	}
	canReturn := found && !watcher.IsTerminated
	if canReturn && heldErr != nil {
		s.log.Warn("pr watch: check watcher operation", "watch", w.ID, "session", w.SessionID, "err", heldErr)
		return false
	}
	if s.waitsForOperation(w.ID, canReturn && held) {
		return false
	}
	return s.deliverFallback(ctx, w, canReturn)
}

func (s *Service) waitsForOperation(watchID string, held bool) bool {
	if !held {
		delete(s.heldSince, watchID)
		return false
	}
	since, ok := s.heldSince[watchID]
	if !ok {
		since = s.now()
		s.heldSince[watchID] = since
	}
	return s.now().Sub(since) < s.heldLimit
}

func (s *Service) deliverFallback(ctx context.Context, w domain.PRWatch, watcherCanReturn bool) bool {
	var sessions []domain.SessionRecord
	if w.ProjectID != "" {
		var err error
		if sessions, err = s.store.ListSessions(ctx, w.ProjectID); err != nil {
			s.log.Warn("pr watch: list fallback sessions", "watch", w.ID, "err", err)
			return false
		}
	}
	orchestrator, found := domain.ActiveOrchestrator(sessions)
	if !found || orchestrator.ID == w.SessionID {
		// A restart or a switch leaves a session exited, not terminated; no_session is for good.
		if watcherCanReturn || slices.ContainsFunc(sessions, func(r domain.SessionRecord) bool {
			return r.Kind == domain.KindOrchestrator && !r.IsTerminated
		}) {
			s.logKept(w)
			return false
		}
		s.log.Warn("pr watch: watcher ended and no orchestrator can take its message", "watch", w.ID, "session", w.SessionID, "pr", w.PRURL)
		return s.finish(ctx, w, domain.PRWatchDeliveryNoSession, "", true)
	}
	sent, err := s.nudger.NudgeSession(ctx, orchestrator.ID, w.DeliveryKey()+":orchestrator", Message(w, true))
	if sent {
		return s.finish(ctx, w, domain.PRWatchDeliverySent, orchestrator.ID, true)
	}
	if err != nil {
		s.log.Warn("pr watch: send to fallback orchestrator", "watch", w.ID, "session", orchestrator.ID, "err", err)
	}
	return false
}

func (s *Service) logKept(w domain.PRWatch) {
	if s.kept[w.ID] {
		return
	}
	s.kept[w.ID] = true
	s.log.Warn("pr watch: kept until the watcher or an orchestrator can take its message", "watch", w.ID, "session", w.SessionID, "pr", w.PRURL)
}

func (s *Service) finish(ctx context.Context, w domain.PRWatch, delivery domain.PRWatchDelivery, to domain.SessionID, fallback bool) bool {
	if _, err := s.store.FinishPRWatchDelivery(ctx, w.ID, delivery, to, fallback, s.now()); err != nil {
		s.log.Warn("pr watch: record delivery", "watch", w.ID, "err", err)
		return false
	}
	delete(s.heldSince, w.ID)
	delete(s.kept, w.ID)
	return true
}

func ended(rec domain.SessionRecord) bool {
	return rec.IsTerminated || rec.Activity.State == domain.ActivityExited
}

func (s *Service) liveSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error) {
	rec, found, err := s.store.GetSession(ctx, id)
	if err != nil {
		return domain.SessionRecord{}, err
	}
	if !found {
		return domain.SessionRecord{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	if rec.IsTerminated {
		return domain.SessionRecord{}, apierr.Conflict("SESSION_TERMINATED", "Session is terminated", nil)
	}
	return rec, nil
}

func (s *Service) resolve(ctx context.Context, rec domain.SessionRecord, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if n, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil {
		if n <= 0 {
			return "", invalidRef()
		}
		if rec.ProjectID == "" {
			return "", apierr.Invalid("PR_REF_NEEDS_URL", "This session has no project; pass the full PR URL", nil)
		}
		urls, err := s.store.ListProjectPRURLsByNumber(ctx, rec.ProjectID, n)
		if err != nil {
			return "", err
		}
		switch len(urls) {
		case 0:
			return "", notTracked(fmt.Sprintf("PR #%d", n), "no session in project "+string(rec.ProjectID)+" owns a pull request with that number")
		case 1:
			return urls[0], nil
		default:
			return "", apierr.Invalid("PR_REF_AMBIGUOUS", fmt.Sprintf("More than one repository in this project has a PR #%d; pass the full PR URL", n), nil)
		}
	}
	u, err := url.Parse(ref)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return "", invalidRef()
	}
	u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

func invalidRef() error {
	return apierr.Invalid("INVALID_PR_REF", "pr must be a pull request URL or a number", nil)
}

func notTracked(pr, why string) error {
	return apierr.Conflict("PR_NOT_TRACKED", fmt.Sprintf(
		"Orchestrator does not track %s: %s. It only sees pull requests a live session owns, so it would not see this one merge. Check it by hand, or claim it into a live session first.",
		pr, why), nil)
}
