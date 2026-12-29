package domain

// DecisionStream names one work stream: a manager session on one machine.
type DecisionStream struct {
	Origin    string
	SessionID SessionID
	Name      string
}

// DeriveDecisionStream finds the highest manager below the project's
// orchestrator that the raising session reports to, directly or through others.
func DeriveDecisionStream(raiser SessionID, sessions []SessionRecord) (SessionRecord, bool) {
	stream, found, _ := NewDecisionStreams(sessions).of(raiser)
	return stream, found
}

// AssignDecisionStreams applies the newest known name to each stream and
// joins a manager's early calls to the stream later calls established.
func AssignDecisionStreams(calls []DecisionCall, streams []DecisionStream) []DecisionCall {
	type streamKey struct {
		origin  string
		session SessionID
	}
	byKey := make(map[streamKey]DecisionStream, len(streams))
	for _, stream := range streams {
		byKey[streamKey{origin: stream.Origin, session: stream.SessionID}] = stream
	}
	result := append([]DecisionCall(nil), calls...)
	for i := range result {
		call := &result[i]
		streamID := call.Raised.StreamSessionID
		if streamID == "" {
			streamID = call.Raised.OwnerSessionID
		}
		stream, ok := byKey[streamKey{origin: call.Origin, session: streamID}]
		if !ok {
			continue
		}
		call.Raised.StreamSessionID = stream.SessionID
		call.Raised.StreamName = stream.Name
	}
	return result
}
