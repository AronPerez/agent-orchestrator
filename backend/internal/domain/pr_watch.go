package domain

import "time"

// PRWatchTTL is how long a watch waits for its pull request before it ends.
const PRWatchTTL = 14 * 24 * time.Hour

// MaxPRWatchSayBytes bounds the text a watch delivers, leaving room in one message for its header.
const MaxPRWatchSayBytes = 2000

// PRWatchOutcome is why a watch fired.
type PRWatchOutcome string

// Outcomes a fired watch records.
const (
	PRWatchMerged    PRWatchOutcome = "merged"
	PRWatchClosed    PRWatchOutcome = "closed"
	PRWatchUntracked PRWatchOutcome = "untracked"
	PRWatchExpired   PRWatchOutcome = "expired"
)

// PRWatchDelivery is the delivery state of a fired watch.
type PRWatchDelivery string

// Delivery states of a fired watch.
const (
	PRWatchDeliveryPending   PRWatchDelivery = "pending"
	PRWatchDeliverySent      PRWatchDelivery = "sent"
	PRWatchDeliveryNoSession PRWatchDelivery = "no_session"
)

// PRWatch is a session's request to be told when a pull request merges or
// closes. Outcome is empty until the watch fires.
type PRWatch struct {
	ID               string
	SessionID        SessionID
	ProjectID        ProjectID
	SessionName      string
	PRURL            string
	PRNumber         int
	Say              string
	CreatedAt        time.Time
	ExpiresAt        time.Time
	FiredAt          *time.Time
	Outcome          PRWatchOutcome
	Delivery         PRWatchDelivery
	DeliveredAt      *time.Time
	DeliveredTo      SessionID
	DeliveryFallback bool
}

// DeliveryKey is the stable identity every delivery attempt of this watch carries.
func (w PRWatch) DeliveryKey() string {
	return "pr-watch:" + w.ID
}
