// Package ledgertest provides an in-memory decision ledger and the conformance
// suite that holds it and the SQLite store to the same sync behavior.
package ledgertest

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// MemLedger is an in-memory decision ledger for one machine. Local appends
// assign sequence and stamp exactly as the store does, and synced entries go
// through the same domain apply rules, so convergence tests over MemLedger
// speak for the real store as long as the conformance suite passes on both.
type MemLedger struct {
	HostID string
	// NoRepairs makes this ledger behave like a build without identity
	// repair: repair entries are stored like any unknown kind, and nothing
	// is skipped or moved out because of them.
	NoRepairs bool

	mu        sync.Mutex
	byID      map[string]domain.DecisionEntry
	byOrigin  map[string]map[int64]domain.DecisionEntry
	conflicts []domain.DecisionSyncConflict
	// archived holds entries an identity repair moved out of the log, by id.
	archived map[string]ArchivedEntry
}

// ArchivedEntry is an entry an identity repair moved out of the log.
type ArchivedEntry struct {
	Entry    domain.DecisionEntry
	RepairID string
	At       time.Time
}

// NewMemLedger returns an empty ledger for hostID.
func NewMemLedger(hostID string) *MemLedger {
	return &MemLedger{
		HostID:   hostID,
		byID:     map[string]domain.DecisionEntry{},
		byOrigin: map[string]map[int64]domain.DecisionEntry{},
		archived: map[string]ArchivedEntry{},
	}
}

// Clone returns an independent copy of the ledger, as a copied data
// directory would be.
func (l *MemLedger) Clone() *MemLedger {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := NewMemLedger(l.HostID)
	out.NoRepairs = l.NoRepairs
	for _, e := range l.byID {
		out.insertLocked(e)
	}
	out.conflicts = slices.Clone(l.conflicts)
	for id, a := range l.archived {
		out.archived[id] = a
	}
	return out
}

// Archived returns the entries identity repairs moved out of the log.
func (l *MemLedger) Archived() map[string]ArchivedEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]ArchivedEntry, len(l.archived))
	for id, a := range l.archived {
		out[id] = a
	}
	return out
}

// Append writes a local entry as this machine: origin, sequence and stamp are
// assigned the way the store assigns them.
func (l *MemLedger) Append(entry domain.DecisionEntry, now time.Time) domain.DecisionEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry.Origin = l.HostID
	entry.OriginSeq = l.highestLocked(l.HostID) + 1
	newest := domain.DecisionStamp{}
	if len(l.byID) > 0 {
		all := l.sortedLocked()
		last := all[len(all)-1]
		newest = last.Stamp
	}
	entry.Stamp = newest.Next(now.UnixMilli())
	if entry.WrittenAt.IsZero() {
		entry.WrittenAt = now
	}
	l.insertLocked(entry)
	return entry
}

// Entries returns every stored entry in ledger order.
func (l *MemLedger) Entries() []domain.DecisionEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sortedLocked()
}

// Calls returns every call reduced from the stored entries, keyed by id.
func (l *MemLedger) Calls() map[string]domain.DecisionCall {
	byCall := map[string][]domain.DecisionEntry{}
	for _, e := range l.Entries() {
		byCall[e.CallID] = append(byCall[e.CallID], e)
	}
	out := map[string]domain.DecisionCall{}
	for id, entries := range byCall {
		if call, ok := domain.ReduceDecisionCall(entries); ok {
			out[id] = call
		}
	}
	return out
}

// CallsJSON returns Calls encoded deterministically, for equality checks.
func (l *MemLedger) CallsJSON() string {
	raw, err := json.Marshal(l.Calls())
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// Conflicts returns the recorded conflicts.
func (l *MemLedger) Conflicts() []domain.DecisionSyncConflict {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.conflicts)
}

// DecisionVector implements decisionsync.Ledger.
func (l *MemLedger) DecisionVector(context.Context) (domain.DecisionVector, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.vectorLocked(), nil
}

// DecisionHeads implements decisionsync.Ledger.
func (l *MemLedger) DecisionHeads(context.Context) (domain.DecisionHeads, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	stopped := domain.LowestDecisionSyncConflicts(l.conflicts)
	heads := domain.DecisionHeads{}
	for origin := range l.byOrigin {
		seq := l.highestLocked(origin)
		e := l.byOrigin[origin][seq]
		_, isStopped := stopped[origin]
		heads[origin] = domain.DecisionHead{Seq: seq, ID: e.ID, WrittenAt: e.WrittenAt, Stopped: isStopped}
	}
	return heads, nil
}

// ListDecisionEntriesAfter implements decisionsync.Ledger.
func (l *MemLedger) ListDecisionEntriesAfter(_ context.Context, have domain.DecisionVector, maxEntries, maxBytes int) ([]domain.DecisionEntry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if maxEntries < 1 {
		maxEntries = 1
	}
	return domain.PageDecisionEntries(l.vectorLocked(), domain.LowestDecisionSyncConflicts(l.conflicts), have, maxEntries, maxBytes,
		func(origin string, after, before int64, limit int) ([]domain.DecisionEntry, error) {
			var out []domain.DecisionEntry
			for seq, e := range l.byOrigin[origin] {
				if seq > after && seq < before {
					out = append(out, e)
				}
			}
			slices.SortFunc(out, func(a, b domain.DecisionEntry) int { return cmp.Compare(a.OriginSeq, b.OriginSeq) })
			if len(out) > limit {
				out = out[:limit]
			}
			return out, nil
		})
}

// ApplyDecisionEntries implements decisionsync.Ledger. Like the store, a
// failing batch stores nothing.
func (l *MemLedger) ApplyDecisionEntries(_ context.Context, peerHostID string, entries []domain.DecisionEntry, now time.Time) (domain.DecisionApplyResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	view := &memView{l: l}
	stopped := map[string]bool{}
	for _, c := range l.conflicts {
		stopped[c.Origin] = true
	}
	result, callIDs, err := domain.ApplyDecisionSyncBatch(view, peerHostID, entries, l.vectorLocked(), stopped, now)
	if err != nil {
		return domain.DecisionApplyResult{}, err
	}
	view.commit()
	all := l.sortedLocked()
	for _, id := range callIDs {
		var callEntries []domain.DecisionEntry
		for _, e := range all {
			if e.CallID == id {
				callEntries = append(callEntries, e)
			}
		}
		if call, ok := domain.ReduceDecisionCall(callEntries); ok {
			result.Calls = append(result.Calls, call)
		}
	}
	return result, nil
}

// DecisionOriginIDs implements decisionsync.Ledger.
func (l *MemLedger) DecisionOriginIDs(_ context.Context, origin string, from int64, limit int) ([]domain.DecisionOriginID, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []domain.DecisionOriginID
	for seq, e := range l.byOrigin[origin] {
		if seq >= from {
			out = append(out, domain.DecisionOriginID{Seq: seq, ID: e.ID})
		}
	}
	slices.SortFunc(out, func(a, b domain.DecisionOriginID) int { return cmp.Compare(a.Seq, b.Seq) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListDecisionSyncConflicts implements decisionsync.RepairStore.
func (l *MemLedger) ListDecisionSyncConflicts(context.Context) ([]domain.DecisionSyncConflict, error) {
	return l.Conflicts(), nil
}

// DecisionEntriesFrom implements decisionsync.RepairStore.
func (l *MemLedger) DecisionEntriesFrom(_ context.Context, origin string, from int64) ([]domain.DecisionEntry, error) {
	var out []domain.DecisionEntry
	for _, e := range l.Entries() {
		if e.Origin == origin && e.OriginSeq >= from {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b domain.DecisionEntry) int { return cmp.Compare(a.OriginSeq, b.OriginSeq) })
	return out, nil
}

// ReissueDecisionFork implements decisionsync.RepairStore as the store does.
func (l *MemLedger) ReissueDecisionFork(_ context.Context, plan domain.DecisionRepairPlan, newID func() string, now time.Time) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.byID {
		if e.CallID == domain.DecisionRepairCallID(plan.RepairID) {
			return false, nil
		}
	}
	fork := make([]domain.DecisionEntry, 0, len(plan.ForkIDs))
	for _, id := range plan.ForkIDs {
		e, ok := l.byID[id]
		if !ok {
			return false, errors.Errorf("fork entry %s is not held", id)
		}
		fork = append(fork, e)
	}
	through := plan.ForkThrough(fork)
	for seq, e := range l.byOrigin[plan.Origin] {
		if seq > through {
			fork = append(fork, e)
		}
	}
	slices.SortFunc(fork, func(a, b domain.DecisionEntry) int { return cmp.Compare(a.OriginSeq, b.OriginSeq) })
	newest := domain.DecisionStamp{}
	if all := l.sortedLocked(); len(all) > 0 {
		newest = all[len(all)-1].Stamp
	}
	entries, err := domain.BuildDecisionRepairEntries(domain.DecisionRepairInput{
		RepairID: plan.RepairID, Origin: plan.Origin, FromSeq: plan.FromSeq, NewOrigin: plan.NewOrigin,
		StartSeq: l.highestLocked(plan.NewOrigin) + 1, Fork: fork, Stamp: newest.Next(now.UnixMilli()), Now: now, NewID: newID,
	})
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		l.insertLocked(e)
	}
	return true, nil
}

// ArchiveDecisionFork implements decisionsync.RepairStore as the store does.
func (l *MemLedger) ArchiveDecisionFork(_ context.Context, repairID string, now time.Time) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	view := &memView{l: l}
	_, complete, err := domain.FinishDecisionRepair(view, repairID, now)
	if err != nil {
		return false, err
	}
	view.commit()
	return complete, nil
}

// CheckDecisionHeads implements decisionsync.Ledger.
func (l *MemLedger) CheckDecisionHeads(_ context.Context, peerHostID string, heads domain.DecisionHeads, now time.Time) ([]domain.DecisionSyncConflict, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	view := &memView{l: l}
	out, err := domain.CheckDecisionSyncHeads(view, peerHostID, heads, now)
	if err != nil {
		return nil, err
	}
	view.commit()
	return out, nil
}

func (l *MemLedger) vectorLocked() domain.DecisionVector {
	v := domain.DecisionVector{}
	for origin := range l.byOrigin {
		v[origin] = l.highestLocked(origin)
	}
	return v
}

func (l *MemLedger) highestLocked(origin string) int64 {
	var highest int64
	for seq := range l.byOrigin[origin] {
		highest = max(highest, seq)
	}
	return highest
}

func (l *MemLedger) insertLocked(e domain.DecisionEntry) {
	e.Payload = slices.Clone(e.Payload)
	l.byID[e.ID] = e
	if l.byOrigin[e.Origin] == nil {
		l.byOrigin[e.Origin] = map[int64]domain.DecisionEntry{}
	}
	l.byOrigin[e.Origin][e.OriginSeq] = e
}

func (l *MemLedger) sortedLocked() []domain.DecisionEntry {
	out := make([]domain.DecisionEntry, 0, len(l.byID))
	for _, e := range l.byID {
		out = append(out, e)
	}
	slices.SortFunc(out, domain.CompareDecisionEntries)
	return out
}

// memView stages a batch's writes so a failing batch stores nothing, like the
// store's transaction. Inserts land before archive moves and conflict clears,
// the order the apply rules make them in.
type memView struct {
	l         *MemLedger
	inserted  []domain.DecisionEntry
	conflicts []domain.DecisionSyncConflict
	archive   []ArchivedEntry
	cleared   []string
}

func (v *memView) gone(id string) bool {
	return slices.ContainsFunc(v.archive, func(a ArchivedEntry) bool { return a.Entry.ID == id })
}

// all is every entry the batch would leave in the log.
func (v *memView) all() []domain.DecisionEntry {
	var out []domain.DecisionEntry
	for _, e := range v.l.byID {
		if !v.gone(e.ID) {
			out = append(out, e)
		}
	}
	for _, e := range v.inserted {
		if !v.gone(e.ID) {
			out = append(out, e)
		}
	}
	return out
}

func (v *memView) RepairEntries() ([]domain.DecisionEntry, error) {
	if v.l.NoRepairs {
		return nil, nil
	}
	var out []domain.DecisionEntry
	for _, e := range v.all() {
		if e.Kind == domain.DecisionKindIdentityRepaired {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b domain.DecisionEntry) int {
		return cmp.Or(cmp.Compare(a.Origin, b.Origin), cmp.Compare(a.OriginSeq, b.OriginSeq))
	})
	return out, nil
}

func (v *memView) ArchiveForked(repairID string, ids []string, now time.Time) ([]domain.DecisionEntry, error) {
	var moved []domain.DecisionEntry
	for _, id := range ids {
		e, ok, _ := v.EntryByID(id)
		if !ok || v.gone(id) {
			continue
		}
		v.archive = append(v.archive, ArchivedEntry{Entry: e, RepairID: repairID, At: now})
		moved = append(moved, e)
	}
	return moved, nil
}

func (v *memView) OriginIDsFrom(origin string, from int64) ([]domain.DecisionOriginID, error) {
	var out []domain.DecisionOriginID
	for _, e := range v.all() {
		if e.Origin == origin && e.OriginSeq >= from {
			out = append(out, domain.DecisionOriginID{Seq: e.OriginSeq, ID: e.ID})
		}
	}
	slices.SortFunc(out, func(a, b domain.DecisionOriginID) int { return cmp.Compare(a.Seq, b.Seq) })
	return out, nil
}

func (v *memView) ClearConflicts(origin string) error {
	v.cleared = append(v.cleared, origin)
	return nil
}

func (v *memView) EntryByID(id string) (domain.DecisionEntry, bool, error) {
	for _, e := range v.inserted {
		if e.ID == id {
			return e, true, nil
		}
	}
	e, ok := v.l.byID[id]
	return e, ok, nil
}

func (v *memView) EntryAt(origin string, seq int64) (domain.DecisionEntry, bool, error) {
	for _, e := range v.inserted {
		if e.Origin == origin && e.OriginSeq == seq {
			return e, true, nil
		}
	}
	e, ok := v.l.byOrigin[origin][seq]
	return e, ok, nil
}

func (v *memView) Insert(e domain.DecisionEntry) error {
	v.inserted = append(v.inserted, e)
	return nil
}

func (v *memView) RecordConflict(c domain.DecisionSyncConflict) (bool, error) {
	for _, existing := range append(slices.Clone(v.l.conflicts), v.conflicts...) {
		if existing.Origin == c.Origin && existing.OriginSeq == c.OriginSeq {
			return false, nil
		}
	}
	v.conflicts = append(v.conflicts, c)
	return true, nil
}

func (v *memView) commit() {
	for _, e := range v.inserted {
		v.l.insertLocked(e)
	}
	v.l.conflicts = append(v.l.conflicts, v.conflicts...)
	for _, a := range v.archive {
		v.l.archiveLocked(a)
	}
	for _, origin := range v.cleared {
		v.l.conflicts = slices.DeleteFunc(v.l.conflicts, func(c domain.DecisionSyncConflict) bool { return c.Origin == origin })
	}
}

func (l *MemLedger) archiveLocked(a ArchivedEntry) {
	if _, ok := l.byID[a.Entry.ID]; !ok {
		return
	}
	delete(l.byID, a.Entry.ID)
	delete(l.byOrigin[a.Entry.Origin], a.Entry.OriginSeq)
	if len(l.byOrigin[a.Entry.Origin]) == 0 {
		delete(l.byOrigin, a.Entry.Origin)
	}
	l.archived[a.Entry.ID] = a
}
