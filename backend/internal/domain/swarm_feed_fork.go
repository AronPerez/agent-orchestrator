package domain

import "time"

// SwarmEntryKind names what one feed entry is. Readers must allow for kinds
// added later.
type SwarmEntryKind string

// The kinds of feed entry.
const (
	SwarmEntryAssignment SwarmEntryKind = "assignment"
	SwarmEntryMessage    SwarmEntryKind = "message"
	SwarmEntryReport     SwarmEntryKind = "report"
	SwarmEntryQuestion   SwarmEntryKind = "question"
)

// SwarmFeedEntry is one thing a session of a swarm said.
type SwarmFeedEntry struct {
	ID   string          `json:"id" description:"Stable for one entry: replace an entry already held with the same id."`
	At   time.Time       `json:"at"`
	Kind SwarmEntryKind  `json:"kind" enum:"assignment,message,report,question" description:"Allow for kinds added later."`
	From SwarmFeedParty  `json:"from"`
	To   *SwarmFeedParty `json:"to,omitempty" description:"Absent on a question, and on a report whose receiver is unknown or in another project."`
	Text string          `json:"text" description:"At most the first 600 characters."`
	// Truncated says Text was cut.
	Truncated      bool          `json:"truncated"`
	State          string        `json:"state,omitempty" description:"A report's state or a question's status."`
	MayBeOtherWork bool          `json:"mayBeOtherWork" description:"One side also has work outside this swarm, so the entry may belong to that."`
	Chat           *SwarmChatRef `json:"chat,omitempty" description:"Where the whole entry is in a chat; absent on a report."`
}

// SwarmFeedParty is one side of a feed entry.
type SwarmFeedParty struct {
	SessionID SessionID `json:"sessionId"`
	Name      string    `json:"name,omitempty"`
}

// SwarmChatRef points at a row of a session's chat.
type SwarmChatRef struct {
	SessionID SessionID `json:"sessionId"`
	Sequence  int64     `json:"sequence"`
}

// SwarmFeedGaps says what an old swarm's feed can no longer show.
type SwarmFeedGaps struct {
	DeletedSessions     []SessionID `json:"deletedSessions" description:"Their chats and reports are gone; messages they sent into other chats stay."`
	ReportsMayBeMissing bool        `json:"reportsMayBeMissing" description:"The swarm is older than the project keeps delivered reports."`
}

// SwarmFeed is one page of what a swarm's sessions said, newest first.
type SwarmFeed struct {
	Entries    []SwarmFeedEntry
	NextCursor string
	Gaps       SwarmFeedGaps
}

// SwarmFeedQuery selects the rows of one page of a swarm's feed.
type SwarmFeedQuery struct {
	ProjectID ProjectID
	// Members are the sessions whose messages to each other belong to the swarm.
	Members []SessionID
	// Speakers are the members whose reports and questions belong to it.
	Speakers []SessionID
	// Reused sessions have other work: their reports count only when a member received them.
	Reused []SessionID
	From   time.Time
	Until  *time.Time
	// AfterAt and AfterID skip to what follows that entry; AfterID is empty for the first page.
	AfterAt time.Time
	AfterID string
	// Limit bounds the rows of each source.
	Limit int64
}
