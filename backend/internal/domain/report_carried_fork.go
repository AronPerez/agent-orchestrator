package domain

import "time"

// CarriedReports are reports that a message saved in a chat already carries.
type CarriedReports struct {
	TurnID          string
	SessionID       SessionID
	ClientMessageID string
	SavedAt         time.Time
	Reports         []ReportRecord
}
