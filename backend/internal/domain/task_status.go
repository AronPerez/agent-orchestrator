package domain

import (
	"context"
	"time"
)

// TurnlessWorkReader reports whether one of these sessions is a chat still at
// work that no turn shows, as one woken by its own background job is.
type TurnlessWorkReader func(ctx context.Context, sessionIDs []string) (bool, error)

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
