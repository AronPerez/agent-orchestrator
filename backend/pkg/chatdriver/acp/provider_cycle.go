package acp

import (
	"encoding/json"
	"maps"
	"strings"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// A provider cycle is work the agent starts on its own while AO has no turn in
// flight: Antigravity and Claude Code both answer a background command or task
// that finished after the turn ended. ACP has no prompt, and so no turn, for
// it. Its output stays turn-less, as before, but it gets its own item ids, so a
// later cycle does not append to an earlier cycle's message, and its message
// and reasoning are settled when it ends instead of streaming forever.
//
// Antigravity marks neither end of a cycle. It closes every model response with
// a usage_update, and a response that calls a tool reports the call right
// after it, so a usage_update with none of the cycle's tools open, followed by
// providerCycleSettleGrace of quiet, ends the cycle. providerCycleQuietWait is
// the fallback for an agent that sends no usage_update. Either way, the next
// AO turn ends an open cycle before it starts. An agent that reports its own
// running and idle states (Claude Code) ends the cycle with its idle instead.
var (
	providerCycleSettleGrace = 3 * time.Second
	providerCycleQuietWait   = 30 * time.Second
)

// providerCyclePrefix starts every cycle id, so a compaction the agent ran in a
// cycle, tracked by the cycle's id, keeps its row turn-less like the cycle's
// other items.
const providerCyclePrefix = "cycle-"

// compactionRowTurn is the turn a compaction's row belongs to: the turn it ran
// in, or none for one in a provider cycle.
func compactionRowTurn(key string) string {
	if strings.HasPrefix(key, providerCyclePrefix) {
		return ""
	}
	return key
}

type providerCycle struct {
	id                 string
	items              map[string]bool // message, reasoning and subagent-message ids
	tools              map[string]bool // tool calls started in this cycle
	adopted            map[string]bool // item ids of tools still running at a live reconnect
	handedBack         bool            // no output since AdoptTurnlessWork opened it
	keepState, over    bool            // see ports.ChatTurnlessWork; only while handedBack
	storedThoughts     map[string]bool // reasoning handed back, whose text only the store has whole
	messageSegment     int
	thoughtSegment     int
	openUnnamedMessage string
	openUnnamedThought string
	timerGen           int
	timer              *time.Timer
	lastSeen           time.Time
	// settled is what the cycle left open when it was detached, with any text
	// that arrived after; nil while it is open. Guarded by mu.
	settled *settledCycle
}

// settledCycle is the text of a cycle's items, to complete them with.
type settledCycle struct {
	messages map[string]string
	thoughts map[string]string
	// storedThoughts is the reasoning to complete with the text the store has.
	storedThoughts map[string]bool
	// thoughtParents is the launch a child's reasoning files under, by item id.
	thoughtParents map[string]string
	nested         map[string]nestedMessageState
}

// enterProviderCycleLocked returns the cycle a turn-less update belongs to,
// opening one for agent output. Updates that are not output (usage, a late
// update for an earlier turn's tool) join an open cycle but never open one. It
// stops the cycle's settle timer: the update re-arms it once it has been
// applied. The caller holds mu, and read activeTurn as empty under that same
// hold, so a cycle never opens once a turn has started.
func (c *conversation) enterProviderCycleLocked(update acpsdk.SessionUpdate) (*providerCycle, bool) {
	output := update.AgentMessageChunk != nil || update.AgentThoughtChunk != nil ||
		update.ToolCall != nil || update.Plan != nil
	if update.ToolCallUpdate != nil {
		// A tool AO never saw start is output of the cycle it belongs to, and so is
		// one the user allowed after the turn that announced it.
		id := string(update.ToolCallUpdate.ToolCallId)
		output = c.tools[id] == nil || c.allowedTools[c.providerItemID(id)]
	}
	if update.SessionInfoUpdate != nil {
		if compaction := compactionStatusMeta(update.SessionInfoUpdate.Meta); compaction != nil {
			// So is a compaction the agent runs on its own, which it can start
			// before it writes anything. Only its start, or a step of one under
			// way, counts: an outcome with nothing open is the late report of a
			// compaction that already ended, as when Stop cancels AO's own
			// /compact, and must not leave the agent looking busy.
			status, _ := compaction["status"].(string)
			if status == "started" || c.providerCompaction != nil {
				output = true
			}
		}
	}
	cycle := c.cycle
	opened := false
	if cycle == nil {
		// A detaching conversation still saves what it reads until its host lets go.
		if !output || (c.closed && !c.detaching) {
			return nil, false
		}
		cycle = newProviderCycle()
		c.cycle = cycle
		opened = !c.providerReportsState
	} else if cycle.handedBack && output {
		cycle.handedBack = false
		opened = !c.providerReportsState
	}
	cycle.timerGen++
	if cycle.timer != nil {
		cycle.timer.Stop()
		cycle.timer = nil
	}
	cycle.lastSeen = time.Now()
	if (update.AgentMessageChunk != nil && parentToolUseID(update.AgentMessageChunk.Meta) == "") ||
		(update.AgentThoughtChunk != nil && parentToolUseID(update.AgentThoughtChunk.Meta) == "") {
		// The agent went on without ever reporting the tools it was allowed.
		c.allowedTools = nil
	}
	if update.ToolCall != nil {
		c.trackCycleToolLocked(cycle, string(update.ToolCall.ToolCallId))
	} else if update.ToolCallUpdate != nil && output {
		c.trackCycleToolLocked(cycle, string(update.ToolCallUpdate.ToolCallId))
	}
	return cycle, opened
}

func newProviderCycle() *providerCycle {
	return &providerCycle{id: providerCyclePrefix + uuid.NewString(), items: map[string]bool{}, tools: map[string]bool{}}
}

// trackCycleToolLocked has the tool's own status hold the cycle from here on.
func (c *conversation) trackCycleToolLocked(cycle *providerCycle, id string) {
	cycle.tools[id] = true
	delete(cycle.adopted, c.providerItemID(id))
	delete(c.allowedTools, c.providerItemID(id))
}

// noteToolDecision keeps a cycle from ending while a tool the user allowed can
// be running, and lets it end without one the user refused. It runs before the
// answer reaches the chat or the agent. Taking cycleStateMu puts the idle of a
// cycle that is ending right now before the answer.
func (c *conversation) noteToolDecision(request *parkedPermission, optionID string) {
	if request.toolID == "" {
		return
	}
	var option struct {
		Kind ports.ChatDecisionKind `json:"kind"`
	}
	_ = json.Unmarshal(request.options[optionID], &option)
	c.cycleStateMu.Lock()
	defer c.cycleStateMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.activeTurn != "" {
		return
	}
	itemID := c.providerItemID(request.toolID)
	switch {
	case option.Kind.Rejects():
		if c.cycle != nil {
			delete(c.cycle.tools, request.toolID)
			delete(c.cycle.adopted, itemID)
		}
	case !c.cycleTracksToolLocked(request.toolID):
		if c.allowedTools == nil {
			c.allowedTools = map[string]bool{}
		}
		c.allowedTools[itemID] = true
	}
}

// cycleTracksToolLocked reports a tool whose own status holds the open cycle. One
// announced in an earlier turn does not: that turn settled it.
func (c *conversation) cycleTracksToolLocked(id string) bool {
	if c.cycle == nil {
		return false
	}
	tool := c.tools[id]
	return c.cycle.adopted[c.providerItemID(id)] || (c.cycle.tools[id] && (tool == nil || toolStatusOpen(tool.status)))
}

// AdoptTurnlessWork starts the quiet wait of work the chat reads as active when no
// output of the agent does. After an answered request that is all it does.
//
// After a restart it also reopens the cycle a previous daemon was watching, so it
// ends as it would have there, and its messages with it. The daemon's timer and its
// record of the cycle ended with it, and an agent that marks neither end of a
// cycle sends nothing more about one that is over. An agent that reports its own
// state ends it with its idle, which the host replays if no daemon was attached,
// so its cycle holds only the text. An item from before this agent process has no
// end to wait for.
func (c *conversation) AdoptTurnlessWork(work ports.ChatTurnlessWork) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.activeTurn != "" || (c.reportsWorkState && len(work.Messages) == 0 && len(work.Reasoning) == 0) {
		return
	}
	if cycle := c.cycle; cycle != nil {
		cycle.keepState = work.KeepState
		cycle.timerGen++
		if cycle.timer != nil {
			cycle.timer.Stop()
		}
		cycle.lastSeen = time.Now()
		c.armProviderCycleLocked(cycle, false)
		return
	}
	cycle := newProviderCycle()
	cycle.lastSeen = time.Now()
	cycle.handedBack, cycle.keepState, cycle.over = true, work.KeepState, work.Over
	for _, message := range work.Messages {
		// With its text so far: the agent may go on with it, and its completion
		// replaces the stored text.
		cycle.items[message.ProviderItemID] = true
		c.messages[message.ProviderItemID] = message.Text
	}
	cycle.storedThoughts = make(map[string]bool, len(work.Reasoning))
	for _, id := range work.Reasoning {
		cycle.items[id], cycle.storedThoughts[id] = true, true
		c.thoughts[id] = ""
	}
	cycle.adopted = make(map[string]bool, len(work.Running))
	for _, item := range work.Running {
		switch {
		case c.reportsWorkState || item.StartedAt.Before(c.proc.startedAt):
		case item.Unreported:
			if c.allowedTools == nil {
				c.allowedTools = map[string]bool{}
			}
			c.allowedTools[item.ProviderItemID] = true
		default:
			cycle.adopted[item.ProviderItemID] = true
		}
	}
	c.cycle = cycle
	c.armProviderCycleLocked(cycle, false)
}

type itemKind int

const (
	itemMessage itemKind = iota
	itemThought
	itemNested // a subagent's message
)

// appendItemText adds a delta to a streamed item and reports whether the item
// already had text. A cycle's item is tracked in the same hold of mu, so the
// cycle's detach sees the item with all of its text or not at all. If a turn
// detached the cycle after this update entered it, the delta goes on the
// cycle's settled text, never in the turn's maps, and late returns the item to
// complete again after the delta is emitted: the turn's settle may already
// have completed it without the delta.
func (c *conversation) appendItemText(cycle *providerCycle, kind itemKind, id, parentID, delta string) (existed bool, late *settledCycle) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cycle != nil && c.cycle != cycle {
		return cycle.settled.append(kind, id, parentID, delta)
	}
	if cycle != nil {
		cycle.items[id] = true
	} else if c.tookOverTurn {
		c.partialText[id] = true
	}
	switch kind {
	case itemMessage:
		_, existed = c.messages[id]
		c.messages[id] += delta
	case itemThought:
		_, existed = c.thoughts[id]
		c.thoughts[id] += delta
		if parentID != "" {
			if c.thoughtParents == nil {
				c.thoughtParents = map[string]string{}
			}
			c.thoughtParents[id] = parentID
		}
	case itemNested:
		var item nestedMessageState
		item, existed = c.nestedMessages[id]
		item.text += delta
		item.parentID = parentID
		c.nestedMessages[id] = item
	}
	return existed, nil
}

// append adds a late delta to a detached cycle's item and returns that item
// alone, with its whole text, to settle again.
func (s *settledCycle) append(kind itemKind, id, parentID, delta string) (bool, *settledCycle) {
	late := newSettledCycle()
	existed := false
	switch kind {
	case itemMessage:
		_, existed = s.messages[id]
		s.messages[id] += delta
		late.messages[id] = s.messages[id]
	case itemThought:
		_, existed = s.thoughts[id]
		s.thoughts[id] += delta
		late.thoughts[id] = s.thoughts[id]
		late.storedThoughts = s.storedThoughts
		if parentID != "" {
			s.thoughtParents[id] = parentID
		}
		if parent := s.thoughtParents[id]; parent != "" {
			late.thoughtParents[id] = parent
		}
	case itemNested:
		var item nestedMessageState
		item, existed = s.nested[id]
		item.text += delta
		item.parentID = parentID
		s.nested[id] = item
		late.nested[id] = item
	}
	return existed, late
}

func newSettledCycle() *settledCycle {
	return &settledCycle{messages: map[string]string{}, thoughts: map[string]string{},
		thoughtParents: map[string]string{}, nested: map[string]nestedMessageState{}}
}

// armProviderCycle schedules the end of a quiet cycle once none of its tools is
// open. A tool still running holds the cycle; its completion re-arms it.
func (c *conversation) armProviderCycle(cycle *providerCycle, update acpsdk.SessionUpdate) {
	if cycle == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armProviderCycleLocked(cycle, update.UsageUpdate != nil)
}

func (c *conversation) armProviderCycleLocked(cycle *providerCycle, afterUsage bool) {
	if c.cycle != cycle || c.providerReportsState || c.closed || c.providerCycleHeldLocked(cycle) {
		return
	}
	if c.reportsWorkState && cycle.handedBack && !cycle.over {
		return
	}
	// Only a usage_update that is the latest update ends the cycle early. One
	// before a tool call closed the response that asked for the tool; once the
	// tool completes the agent answers its result in a new response, which
	// ends with its own usage_update, so a tool completion waits the fallback.
	wait := providerCycleQuietWait
	if afterUsage {
		wait = providerCycleSettleGrace
	}
	gen := cycle.timerGen
	cycle.timer = time.AfterFunc(wait, func() { c.endQuietProviderCycle(cycle, gen) })
}

// providerCycleHeldLocked reports work of the cycle that is still running,
// however quiet. Its end re-arms the cycle.
func (c *conversation) providerCycleHeldLocked(cycle *providerCycle) bool {
	if len(cycle.adopted) > 0 || len(c.allowedTools) > 0 {
		return true
	}
	for id := range cycle.tools {
		if tool := c.tools[id]; tool != nil && toolStatusOpen(tool.status) {
			return true
		}
	}
	compaction := c.providerCompaction
	return compaction != nil && compaction.turnID == cycle.id && !compaction.finished
}

func (c *conversation) endQuietProviderCycle(cycle *providerCycle, gen int) {
	// Held through the idle report: a cycle opening meanwhile waits to report
	// active until this one has reported idle.
	c.cycleStateMu.Lock()
	defer c.cycleStateMu.Unlock()
	c.mu.Lock()
	// AdoptTurnlessWork can arm the cycle before an update under way has stored
	// the tool it starts, so what holds the cycle is checked again here.
	if c.cycle != cycle || cycle.timerGen != gen || c.closed || c.providerCycleHeldLocked(cycle) {
		c.mu.Unlock()
		return
	}
	c.detachProviderCycleLocked()
	keepState := cycle.handedBack && cycle.keepState
	c.mu.Unlock()
	c.emitEndedCycle(cycle)
	if keepState {
		return
	}
	c.emit(ports.ChatEvent{Kind: ports.ChatEventProviderState, ThreadState: &ports.ChatThreadState{Status: domain.ThreadStatusIdle}})
}

// endProviderCycle settles an open cycle now: the agent said it is idle.
func (c *conversation) endProviderCycle() {
	c.cycleStateMu.Lock()
	defer c.cycleStateMu.Unlock()
	c.mu.Lock()
	cycle := c.detachProviderCycleLocked()
	c.mu.Unlock()
	c.emitEndedCycle(cycle)
}

// settleEndedCycle completes the items of a cycle a turn ended.
func (c *conversation) settleEndedCycle(cycle *providerCycle) {
	if cycle == nil {
		return
	}
	c.cycleStateMu.Lock()
	defer c.cycleStateMu.Unlock()
	c.emitEndedCycle(cycle)
}

// emitEndedCycle completes a detached cycle's items with their text as it is
// now. The caller holds cycleStateMu, which an update holds from changing a
// cycle item through emitting its events, so the items' events reach the
// consumer in the order the items changed and this completion comes after
// every delta already applied to them.
func (c *conversation) emitEndedCycle(cycle *providerCycle) {
	if cycle == nil {
		return
	}
	c.mu.Lock()
	settled := &settledCycle{messages: maps.Clone(cycle.settled.messages),
		thoughts: maps.Clone(cycle.settled.thoughts), thoughtParents: maps.Clone(cycle.settled.thoughtParents),
		nested: maps.Clone(cycle.settled.nested), storedThoughts: cycle.settled.storedThoughts}
	compaction := c.providerCompaction
	if compaction != nil && (compaction.turnID != cycle.id || (!c.closed && compaction.providerID != "" && !compaction.finished)) {
		compaction = nil
	}
	if compaction != nil && !compaction.finished {
		c.providerCompaction = nil
	}
	if c.settledCompaction != nil && c.settledCompaction.turnID == cycle.id {
		c.settledCompaction = nil
	}
	c.mu.Unlock()
	c.emitSettledCycle(settled)
	switch {
	case compaction == nil:
	case compaction.finished:
		c.settleFinishedCompaction(c.emit)
	default:
		c.settleUnreportedCompaction(compaction, c.emit)
	}
}

// detachProviderCycleLocked closes the open cycle and moves what it left open
// onto it, out of the maps a turn settles, and returns it for emitEndedCycle.
func (c *conversation) detachProviderCycleLocked() *providerCycle {
	cycle := c.cycle
	if cycle == nil {
		return nil
	}
	c.cycle = nil
	cycle.timerGen++
	if cycle.timer != nil {
		cycle.timer.Stop()
		cycle.timer = nil
	}
	settled := newSettledCycle()
	settled.storedThoughts = cycle.storedThoughts
	for id := range cycle.items {
		if text, ok := c.messages[id]; ok {
			settled.messages[id] = text
			delete(c.messages, id)
		}
		if text, ok := c.thoughts[id]; ok {
			settled.thoughts[id] = text
			delete(c.thoughts, id)
			if parent, ok := c.thoughtParents[id]; ok {
				settled.thoughtParents[id] = parent
				delete(c.thoughtParents, id)
			}
		}
		if item, ok := c.nestedMessages[id]; ok {
			settled.nested[id] = item
			delete(c.nestedMessages, id)
		}
	}
	cycle.settled = settled
	return cycle
}

// emitSettledCycle completes a cycle's items, turn-less like their deltas.
// Its tools settle by their own updates: one still running when the next turn
// starts keeps running and reports its end there.
func (c *conversation) emitSettledCycle(settled *settledCycle) {
	if settled == nil {
		return
	}
	for _, id := range sortedKeys(settled.messages) {
		c.emit(ports.ChatEvent{Kind: ports.ChatEventMessageCompleted, ProviderItemID: id, Text: settled.messages[id]})
	}
	for _, id := range sortedKeys(settled.thoughts) {
		event := ports.ChatEvent{Kind: ports.ChatEventActivityCompleted, ProviderItemID: id,
			ActivityKind: domain.ActivityKindReasoning, ActivityStatus: domain.ActivityStatusCompleted,
			Summary: "Reasoning", Text: settled.thoughts[id]}
		if settled.storedThoughts[id] {
			event.Text = "" // keeps the stored text, which has the part from before the restart
		}
		if parent := settled.thoughtParents[id]; parent != "" {
			// The completion's detail replaces the start's, so it keeps the link.
			event.Detail = reasoningDetail(parent)
		}
		c.emit(event)
	}
	for _, id := range sortedKeys(settled.nested) {
		item := settled.nested[id]
		detail, _ := json.Marshal(map[string]any{"parentProviderItemId": item.parentID, "nestedAgent": true})
		c.emit(ports.ChatEvent{Kind: ports.ChatEventActivityCompleted, ProviderItemID: id,
			ActivityKind: domain.ActivityKindMCPTool, ActivityStatus: domain.ActivityStatusCompleted,
			Summary: "Subagent response", Text: item.text, Detail: detail})
	}
}

// providerCycleActive reports a cycle the agent is still running, bounded like
// an event-derived background task so a cycle the agent never ends cannot keep
// the session awake forever.
func (c *conversation) providerCycleActive(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cycle != nil && now.Sub(c.cycle.lastSeen) < staleBackgroundTask
}

// keepToolsOutlivingTurn tracks, for an agent whose commands outlive the turn
// that ran them (Config.ToolsOutliveTurn), each command still running when the
// prompt ended normally as a background task, and returns their ids so the
// turn's settlement leaves them running. Their completion arrives later as an
// ordinary tool update, which settles both the row and the task.
func (c *conversation) keepToolsOutlivingTurn(interrupted bool, resp acpsdk.PromptResponse, err error) map[string]bool {
	if !c.toolsOutliveTurn || interrupted || err != nil || resp.StopReason != acpsdk.StopReasonEndTurn {
		return nil
	}
	// The tracker is updated under mu, the lock a completion's status update
	// takes: a completion merged first leaves the tool out here, and one merged
	// after finds the task to finish. Updating after mu was released could
	// record a tool that had just completed as running.
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	var kept map[string]bool
	for _, tool := range c.tools {
		if tool.status != acpsdk.ToolCallStatusInProgress {
			continue
		}
		if kept == nil {
			kept = map[string]bool{}
		}
		kept[tool.id] = true
		input := backgroundObject(tool.rawInput)
		kind, command := "other", ""
		if tool.kind == acpsdk.ToolKindExecute {
			// Antigravity's run_command names its command line CommandLine.
			kind, command = "shell", stringField(input, "command", "cmd", "CommandLine")
		}
		description := stringField(input, "description", "command", "prompt")
		if description == "" {
			description = tool.title
		}
		var startPtr *time.Time
		if !tool.startedAt.IsZero() {
			startPtr = &tool.startedAt
		}
		c.backgroundObserved.Update(ports.ChatBackgroundTask{ID: tool.id, RunID: tool.id, Kind: kind,
			Description: description, Command: command, State: "running", StartedAt: startPtr}, now)
	}
	return kept
}

// reasoningDetail files a child's reasoning under its launch.
func reasoningDetail(parentID string) []byte {
	detail, _ := json.Marshal(map[string]any{"parentProviderItemId": parentID})
	return detail
}
