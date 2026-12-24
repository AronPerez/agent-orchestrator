package domain

// TurnErrorNeverDelivered marks a waiting message that was closed before the
// agent received it. A turn that had already been sent keeps the mid-turn error.
const TurnErrorNeverDelivered = "controller ended before the message was delivered"

// UndeliveredNoticePrefix starts the client message id of the note that tells a
// sender its message never arrived.
const UndeliveredNoticePrefix = "ao-undelivered-"

// UndeliveredMessage is a message from another session that was closed before
// its receiver got it.
type UndeliveredMessage struct {
	TurnID   string
	Receiver SessionID
	Sender   SessionID
	Text     string
	// LostNotes counts the notes about it closed before Sender's agent got them.
	LostNotes int
}
