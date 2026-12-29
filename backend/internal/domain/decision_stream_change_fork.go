package domain

// DecisionStreamChangedPayload names the stream a waiting question belongs to
// from now on. An empty id means no stream; without one the entry says nothing.
type DecisionStreamChangedPayload struct {
	StreamSessionID *SessionID `json:"streamSessionId"`
	StreamName      string     `json:"streamName"`
}

// DecisionStreams finds the streams of one project's sessions.
type DecisionStreams struct {
	byID  map[SessionID]SessionRecord
	leads map[SessionID]bool
}

// NewDecisionStreams reads who reports to whom in sessions.
func NewDecisionStreams(sessions []SessionRecord) DecisionStreams {
	s := DecisionStreams{byID: make(map[SessionID]SessionRecord, len(sessions)), leads: map[SessionID]bool{}}
	for _, session := range sessions {
		s.byID[session.ID] = session
		if manager := session.Manager(); manager != "" && manager != session.ID {
			s.leads[manager] = true
		}
	}
	return s
}

// of returns raiser's stream. known is false when a session on the way up is
// not among the project's sessions, so a higher stream may be missing.
func (s DecisionStreams) of(raiser SessionID) (stream SessionRecord, found, known bool) {
	current, ok := s.byID[raiser]
	visited := map[SessionID]bool{}
	for ok && !visited[current.ID] && current.Kind != KindOrchestrator {
		visited[current.ID] = true
		if s.leads[current.ID] {
			stream, found = current, true
		}
		manager := current.Manager()
		if manager == "" {
			break
		}
		current, ok = s.byID[manager]
	}
	return stream, found, ok
}

// ChangeFor returns the stream a waiting question belongs to now, and false
// when it stays where it is.
func (s DecisionStreams) ChangeFor(call DecisionCall) (DecisionStreamChangedPayload, bool) {
	if call.State != DecisionStateNeedsYou {
		return DecisionStreamChangedPayload{}, false
	}
	recorded := call.Raised.StreamSessionID
	stream, found, known := s.of(call.Raised.OwnerSessionID)
	if !known {
		_, stored := s.byID[recorded]
		known = found && (recorded == "" || stored)
	}
	// A manager keeps its own question when its last worker leaves.
	leftAlone := !found && recorded == call.Raised.OwnerSessionID
	if !known || leftAlone || stream.ID == recorded {
		return DecisionStreamChangedPayload{}, false
	}
	name := stream.DisplayName
	if name == "" {
		name = string(stream.ID)
	}
	return DecisionStreamChangedPayload{StreamSessionID: &stream.ID, StreamName: name}, true
}
