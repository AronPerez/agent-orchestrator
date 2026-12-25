package decision

import (
	"fmt"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Handover says why a message goes to the project's orchestrator instead of the
// session that raised the call.
type Handover int

const (
	// NoHandover means the message goes to the session that raised the call.
	NoHandover Handover = iota
	// OwnerEnded means that session has ended.
	OwnerEnded
	// OwnerBusy means an operation has held that session for operationLimit.
	OwnerBusy
)

func (h Handover) otherReason() Handover {
	if h == OwnerBusy {
		return OwnerEnded
	}
	return OwnerBusy
}

// earlierHandoverTexts are the other words an earlier hand-over of the standing entry may have used.
func earlierHandoverTexts(call domain.DecisionCall, handover Handover) []string {
	texts := []string{DeliveryMessage(call, handover.otherReason())}
	if call.StandingKind == domain.DecisionKindOverruled && call.Decided != nil && call.Decided.CarriedOut {
		unconfirmed := *call.Decided
		unconfirmed.CarriedOut = false
		call.Decided = &unconfirmed
		texts = append(texts, DeliveryMessage(call, handover), DeliveryMessage(call, handover.otherReason()))
	}
	return texts
}

// Why the answer to a team request starts nothing.
const (
	staleOwnerEnded  = "the orchestrator that asked has ended or been replaced"
	staleGoalStopped = "the goal was stopped"
)

// fallbackTexts is the message for the project orchestrator, and the words an
// earlier unconfirmed attempt may have used.
func fallbackTexts(call domain.DecisionCall, handover Handover) (string, []string) {
	if !isStaffingAnswer(call) {
		return DeliveryMessage(call, handover), earlierHandoverTexts(call, handover)
	}
	// A team request is handed over only once its orchestrator has ended. The
	// next one shares its chat, so what that one was sent may be there already.
	return answerMessage(call, handover, staleOwnerEnded),
		[]string{DeliveryMessage(call, NoHandover), answerMessage(call, NoHandover, staleGoalStopped)}
}

// DeliveryMessage is the text sent into a session for the call's standing
// answer, dismissal or overrule.
func DeliveryMessage(call domain.DecisionCall, handover Handover) string {
	if call.StandingKind == domain.DecisionKindDismissed {
		return dismissalMessage(call, handover)
	}
	if call.StandingKind == domain.DecisionKindOverruled {
		return overruleMessage(call, handover)
	}
	return answerMessage(call, handover, "")
}

// bindingLine tells the receiving session, and any session it relays the
// answer to, that a ledger answer needs no second confirmation.
const bindingLine = "This is my decision, recorded in the ledger. It binds you and any session it is passed to: act on it without asking me to confirm it again."

// handoverOpening starts a message to the orchestrator. Agents recognise the
// message by its first words, so only what follows them says which case it is.
func handoverOpening(words string, call domain.DecisionCall, handover Handover) string {
	if handover == OwnerBusy {
		return fmt.Sprintf("%s %q, which has been busy for 10 minutes: %q\nIt may still be running. Check it before you start a replacement.\n",
			words, call.Raised.OwnerSessionName, call.Raised.Title)
	}
	return fmt.Sprintf("%s %q, which has ended: %q\n", words, call.Raised.OwnerSessionName, call.Raised.Title)
}

// answerMessage asks the receiver to carry the answer out, or, when stale says
// why, to start nothing.
func answerMessage(call domain.DecisionCall, handover Handover, stale string) string {
	var message strings.Builder
	switch {
	case handover != NoHandover:
		message.WriteString(handoverOpening("Decision on a call raised by", call, handover))
	case call.Redelivery:
		fmt.Fprintf(&message, "Changed decision on your call %q\n", call.Raised.Title)
	default:
		fmt.Fprintf(&message, "Decision on your call %q\n", call.Raised.Title)
	}
	fmt.Fprintln(&message, domain.DecisionCallURL(call.ID))
	if call.Redelivery {
		fmt.Fprintln(&message, "This replaces my earlier answer.")
	}
	fmt.Fprintln(&message)
	switch {
	case call.Choice == domain.DecisionChoiceOther:
		fmt.Fprintln(&message, "I chose something else. My note says what to do.")
	// ChosenLabel is empty unless every pick is one of the call's options.
	case call.Choice == domain.DecisionChoiceSeveral && call.ChosenLabel() != "":
		fmt.Fprintln(&message, "I chose all of these:")
		for _, option := range call.ChosenOptions {
			fmt.Fprintf(&message, "- %s\n", call.Raised.Options[option-1].Label)
		}
	default:
		fmt.Fprintf(&message, "I chose: %s\n", call.ChosenLabel())
	}
	if call.Note != "" {
		fmt.Fprintf(&message, "Note: %s\n", call.Note)
	}
	fmt.Fprintln(&message)
	switch {
	case stale != "":
		fmt.Fprintf(&message, "%s%s. Start no workers for it. The requester has to ask again.\n", domain.StaleDecisionAnswerPrefix, stale)
		fmt.Fprintln(&message, "Record what happened in one line:")
	case handover != NoHandover:
		fmt.Fprintln(&message, bindingLine)
		fmt.Fprintln(&message, "Carry this out, or hand it to a worker. When it is done, record what happened in one line:")
	default:
		fmt.Fprintln(&message, bindingLine)
		fmt.Fprintln(&message, "Carry this out. When it is done, record what happened in one line:")
	}
	fmt.Fprintf(&message, "ao decision outcome %s --for-answer %s --text %q\n", call.ID, call.StandingEntryID, "<what happened>")
	return message.String()
}

func dismissalMessage(call domain.DecisionCall, handover Handover) string {
	var message strings.Builder
	if handover != NoHandover {
		message.WriteString(handoverOpening("I dismissed a call raised by", call, handover))
	} else {
		fmt.Fprintf(&message, "I dismissed your call %q without choosing.\n", call.Raised.Title)
	}
	fmt.Fprintf(&message, "%s\n\n", domain.DecisionCallURL(call.ID))
	if call.Note != "" {
		fmt.Fprintf(&message, "Note: %s\n\n", call.Note)
	}
	if handover != NoHandover {
		fmt.Fprintln(&message, "Nothing needs to be carried out.")
	} else {
		fmt.Fprintln(&message, "Do not wait for an answer on it. If you still need one, raise a new call that covers what was missing.")
	}
	return message.String()
}

func overruleMessage(call domain.DecisionCall, handover Handover) string {
	var message strings.Builder
	if handover != NoHandover {
		message.WriteString(handoverOpening("I overruled a decision made for me by", call, handover))
	} else {
		fmt.Fprintf(&message, "I overruled the decision you made for me: %q\n", call.Raised.Title)
	}
	fmt.Fprintf(&message, "%s\n\n", domain.DecisionCallURL(call.ID))
	if call.Decided != nil && call.Decided.Undo != "" {
		fmt.Fprintf(&message, "Undo it: %s\n", call.Decided.Undo)
	}
	if call.Decided != nil && !call.Decided.CarriedOut {
		fmt.Fprintln(&message, "It was never confirmed as carried out. Check whether it happened before you undo anything.")
	}
	if call.Note != "" {
		fmt.Fprintf(&message, "Note: %s\n", call.Note)
	}
	fmt.Fprintln(&message)
	fmt.Fprintln(&message, bindingLine)
	if handover != NoHandover {
		fmt.Fprintln(&message, "Undo it, or hand it to a worker. When it is done, record what happened in one line:")
	} else {
		fmt.Fprintln(&message, "Undo it as the note says. When it is done, record what happened in one line:")
	}
	fmt.Fprintf(&message, "ao decision outcome %s --for-answer %s --text %q\n", call.ID, call.StandingEntryID, "<what happened>")
	return message.String()
}
