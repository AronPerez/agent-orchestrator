package domain

import (
	"context"
	"time"
)

// OpenRequest is an approval or question a chat has open that no turn holds.
type OpenRequest struct {
	Session   string
	RequestID string
	// AskedIn is the turn that last started before it was asked, or "".
	AskedIn string
	AskedAt time.Time
}

// TurnlessWork is what the chats of a task are at that no turn shows, as when
// one is woken by its own background job.
type TurnlessWork struct {
	// Waiting is the requests they have open.
	Waiting []OpenRequest
	// Working reports one still at work.
	Working bool
}

// TurnlessWorkReader reads TurnlessWork for these sessions.
type TurnlessWorkReader func(ctx context.Context, sessionIDs []string) (TurnlessWork, error)

// WakeGrace is how long after a background job ends the agent it wakes may
// still show no work at all.
const WakeGrace = 3 * time.Second

// TaskStatus is one reading of a task and the workers it started.
type TaskStatus struct {
	Status     string
	TaskID     string
	SessionIDs []string
	Reason     string
	Fix        string
	Reply      string
	URL        string
	Phase      string
	TurnID     string
	Harness    string
	Turns      []string
}
