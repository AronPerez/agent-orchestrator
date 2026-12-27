package domain

// QueueStop says why the messages waiting in a chat were cancelled, which
// decides when the worker reports they carried reach the agent.
type QueueStop int

const (
	// QueueStoppedBySession is a stop nobody pressed: another session's, or
	// Orchestrator's own. The reports are due again at once. It is the zero value,
	// so that a report never waits for a person who may not come. The session's
	// subagents are stopped with it, and their results are dropped.
	QueueStoppedBySession QueueStop = iota
	// QueueStoppedByPerson is a person's Stop. The reports start nothing by
	// themselves: they go with the next message or wake.
	QueueStoppedByPerson
	// QueueStoppedForSwitch is an agent switch that did not wait for the turn. The
	// reports are due again at once, those of subagents too, which keep running.
	QueueStoppedForSwitch
)

// ReportHeldStopped is the filter reason of a report whose message a person's
// Stop cancelled.
const ReportHeldStopped = "held: stopped"

// ReportBatchStoppedPrefix starts the delivery batch id of such reports. The
// cancelled turn's id follows, so their next delivery is not taken for the
// cancelled message.
const ReportBatchStoppedPrefix = "report-batch:stopped:"

// ReportBatchSentMark in the id of such a batch says that a wake was submitted
// with it. The chat may have that wake, so the batch keeps its key: it takes in
// no other reports and joins no other batch. The mark is not part of the key.
const ReportBatchSentMark = ":sent"
