package persistenthost

import (
	"strconv"
	"time"
)

// ArchivedChat is the chat whose programs are listed.
type ArchivedChat struct {
	DataDir, SessionID string
	Created            time.Time
	Folder             string // its own workspace folder, "" when it has none
}

// Program names a process for a log: never its arguments or environment.
type Program struct {
	PID  int
	Name string
}

// String is the program as a log shows it.
func (p Program) String() string { return strconv.Itoa(p.PID) + " " + p.Name }
