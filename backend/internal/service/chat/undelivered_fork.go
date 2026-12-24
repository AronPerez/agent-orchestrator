package chat

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// undeliveredReason says why, in the note to a sender.
const undeliveredReason = "the agent stopped first"

// undeliveredNoticeLimit bounds one round of notes; a terminal send waits to be accepted.
const undeliveredNoticeLimit = time.Minute

// UndeliveredNotices reaches the senders of messages that never arrived.
type UndeliveredNotices struct {
	// SendTerminal delivers one note to a terminal session. It must treat a
	// repeated clientMessageID as the same note.
	SendTerminal func(ctx context.Context, id domain.SessionID, text, clientMessageID string) error
	// Archiving reports that a session is being ended right now.
	Archiving func(domain.SessionID) bool
}

type undeliveredState struct {
	notices UndeliveredNotices
	pending sync.WaitGroup
	closing atomic.Bool
}

// SetUndeliveredNotices installs delivery after daemon wiring has built the
// session manager.
func (s *Service) SetUndeliveredNotices(notices UndeliveredNotices) {
	s.undelivered.notices = notices
	s.store.OnMessagesUndelivered(s.undeliveredClosed)
}

// undeliveredClosed is told by the store that closing receiver's work since then
// left messages undelivered. The reports they carried are pending again, and
// whoever sent them is told.
func (s *Service) undeliveredClosed(receiver domain.SessionID, since time.Time) {
	s.tellUndelivered(func(ctx context.Context) ([]domain.UndeliveredMessage, error) {
		messages, err := s.store.ListUndeliveredMessagesOfReceiver(ctx, receiver, since)
		// The list waited for the close to commit, so the coordinator can claim
		// the reports now; nothing else would wake a quiet one.
		s.reports.Wake()
		return messages, err
	})
}

// tellSender catches up on notes that could not reach sender before.
func (s *Service) tellSender(sender domain.SessionID) {
	s.tellUndelivered(func(ctx context.Context) ([]domain.UndeliveredMessage, error) {
		return s.store.ListUndeliveredMessagesOfSender(ctx, sender)
	})
}

// tellUndelivered runs apart from the close that set it off: the close has not
// committed yet, its caller can hold a controller gate, and a send takes the sender's.
func (s *Service) tellUndelivered(list func(context.Context) ([]domain.UndeliveredMessage, error)) {
	if s.undelivered.closing.Load() {
		return
	}
	s.undelivered.pending.Add(1)
	go func() {
		defer s.undelivered.pending.Done()
		ctx, cancel := context.WithTimeout(context.Background(), undeliveredNoticeLimit)
		defer cancel()
		messages, err := list(ctx)
		if err != nil {
			s.log.Error("list undelivered messages", "error", err)
			return
		}
		for _, message := range messages {
			if s.undelivered.notices.SendTerminal == nil || s.undelivered.closing.Load() {
				return
			}
			if err := s.sendUndeliveredNote(ctx, message); err != nil {
				s.log.Warn("sender not told its message was not delivered; tried again when its chat starts",
					"sender", message.Sender, "receiver", message.Receiver, "error", err)
			}
		}
	}()
}

func (s *Service) sendUndeliveredNote(ctx context.Context, message domain.UndeliveredMessage) error {
	archiving := func(id domain.SessionID) bool {
		return s.undelivered.notices.Archiving != nil && s.undelivered.notices.Archiving(id)
	}
	if archiving(message.Sender) {
		return nil
	}
	sender, found, err := s.sessions.GetSession(ctx, message.Sender)
	if err != nil || !found || sender.IsTerminated {
		return errors.WithStack(err)
	}
	// Ask before reading the record: an archive ends by marking it terminated.
	archived := archiving(message.Receiver)
	receiver, found, err := s.sessions.GetSession(ctx, message.Receiver)
	if err != nil {
		return errors.WithStack(err)
	}
	name := strings.NewReplacer("[", "(", "]", ")").Replace(
		cmp.Or(strings.TrimSpace(receiver.DisplayName), string(message.Receiver)))
	note := fmt.Sprintf("Your message to [%s](ao://sessions/%s/%s) was not delivered: %s.",
		name, receiver.ProjectID, message.Receiver, undeliveredReason)
	if !archived && found && !receiver.IsTerminated {
		note += " Send it again if it is still needed."
	}
	quoted := strings.TrimPrefix(message.Text, "[from "+string(message.Sender)+"] ")
	id := domain.UndeliveredNoticePrefix + message.TurnID
	if message.LostNotes > 0 {
		// A closed note keeps its id, so the next one needs its own.
		id = fmt.Sprintf("%s:%d", id, message.LostNotes)
	}
	full := note + "\n\nYour message:\n" + quoted
	if domain.NormalizeSessionMode(sender.Mode) == domain.SessionModeChat {
		return s.noteRunningChat(ctx, sender, full, id)
	}
	err = s.undelivered.notices.SendTerminal(ctx, message.Sender, full, id)
	if errors.Is(err, domain.ErrReportDeliveryTruncated) {
		// The terminal cut the note: say what was lost without quoting it.
		err = s.undelivered.notices.SendTerminal(ctx, message.Sender, note, id+":recovery")
	}
	return errors.WithStack(err)
}

// noteRunningChat puts a note in sender's chat only while its agent runs: a note
// is never a reason to start one. A note not sent here is owed until it starts.
func (s *Service) noteRunningChat(ctx context.Context, sender domain.SessionRecord, text, clientMessageID string) error {
	restarting, err := s.checkOtherWriter(ctx, sender)
	if restarting {
		// It was running until this check stopped it; its start sends the note.
		s.startBackgroundWake(sender.ID)
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}
	controller, release, err := s.admitController(ctx, sender.ID, queueIfAsleep)
	if errors.Is(err, errAsleep) || errors.Is(err, ErrNoController) {
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}
	defer release()
	_, err = controller.Send(ctx, ports.ChatUserMessage{
		Text: text, ClientMessageID: clientMessageID, Origin: domain.MessageOriginAutomation,
	})
	return errors.WithStack(err)
}
