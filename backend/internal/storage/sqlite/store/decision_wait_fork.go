package store

import (
	"context"
	"database/sql"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

type decisionWaitState struct {
	txMu         sync.Mutex
	epoch        string
	revision     int64
	available    bool
	changed      chan struct{}
	transactions map[*gen.Queries]bool
}

func newDecisionWaitState() *decisionWaitState {
	return &decisionWaitState{epoch: uuid.NewString(), changed: make(chan struct{}), transactions: map[*gen.Queries]bool{}}
}

// SetDecisionWaitAvailable enables waiting history only while the owner holds its data-directory lock.
func (s *Store) SetDecisionWaitAvailable(available bool) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.decisionWait.available != available {
		s.decisionWait.available = available
		s.invalidateDecisionWait()
	}
}

func (s *Store) invalidateDecisionWait() {
	state := s.decisionWait
	if state.revision == math.MaxInt64 {
		s.resetDecisionWait()
		return
	}
	state.revision++
	close(state.changed)
	state.changed = make(chan struct{})
}

func (s *Store) resetDecisionWait() {
	state := s.decisionWait
	state.epoch, state.revision = uuid.NewString(), 0
	close(state.changed)
	state.changed = make(chan struct{})
}

func (s *Store) resetDecisionWaitAfterCommitError(q *gen.Queries) {
	s.decisionWait.txMu.Lock()
	changed := s.decisionWait.transactions[q]
	s.decisionWait.txMu.Unlock()
	if changed {
		s.resetDecisionWait()
	}
}

func (s *Store) beginDecisionWaitTransaction(q *gen.Queries) {
	s.decisionWait.txMu.Lock()
	defer s.decisionWait.txMu.Unlock()
	s.decisionWait.transactions[q] = false
}

func (s *Store) markDecisionWaitTransaction(q *gen.Queries) {
	s.decisionWait.txMu.Lock()
	defer s.decisionWait.txMu.Unlock()
	s.decisionWait.transactions[q] = true
}

func (v *sqlDecisionApplyView) decisionWaitMutated() {
	if v.waitStore != nil {
		v.waitStore.markDecisionWaitTransaction(v.q)
	}
}

func (s *Store) endDecisionWaitTransaction(q *gen.Queries, committed bool) {
	s.decisionWait.txMu.Lock()
	changed := s.decisionWait.transactions[q]
	delete(s.decisionWait.transactions, q)
	s.decisionWait.txMu.Unlock()
	if committed && changed {
		s.invalidateDecisionWait()
	}
}

// DecisionWaitVersion returns the current disposable wait-state identity.
func (s *Store) DecisionWaitVersion(ctx context.Context) (domain.DecisionWaitSnapshot, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.DecisionWaitSnapshot{}, err
	}
	defer s.writeMu.Unlock()
	return s.decisionWaitVersion(), nil
}

func (s *Store) decisionWaitVersion() domain.DecisionWaitSnapshot {
	return domain.DecisionWaitSnapshot{
		State:     domain.DecisionWaitState{Epoch: s.decisionWait.epoch, Revision: s.decisionWait.revision},
		Available: s.decisionWait.available, Invalidated: s.decisionWait.changed,
	}
}

// DecisionWaitPage validates acknowledgements and pages within one writer-fenced SQL snapshot.
func (s *Store) DecisionWaitPage(ctx context.Context, peer string, have domain.DecisionVector, actual domain.DecisionHeads, after *domain.DecisionWaitState, maxEntries, maxBytes int, now time.Time) (domain.DecisionWaitSnapshot, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.DecisionWaitSnapshot{}, err
	}
	defer s.writeMu.Unlock()
	page := s.decisionWaitVersion()
	if !page.Available {
		return page, nil
	}
	err := s.inTx(ctx, "read decision wait page", func(q *gen.Queries) error {
		conflicts, err := domain.CheckDecisionSyncHeads(&sqlDecisionApplyView{waitStore: s, ctx: ctx, q: q}, peer, actual, now)
		if err != nil {
			return err
		}
		rows, err := q.DecisionHeads(ctx)
		if err != nil {
			return err
		}
		stopped, err := q.ListDecisionSyncConflicts(ctx)
		if err != nil {
			return err
		}
		stoppedAt := map[string]int64{}
		for _, c := range stopped {
			if at, ok := stoppedAt[c.Origin]; !ok || c.OriginSeq < at {
				stoppedAt[c.Origin] = c.OriginSeq
			}
		}
		page.Heads = domain.DecisionHeads{}
		for _, row := range rows {
			_, halted := stoppedAt[row.Origin]
			page.Heads[row.Origin] = domain.DecisionHead{Seq: row.OriginSeq, ID: row.ID, WrittenAt: row.WrittenAt.UTC(), Stopped: halted}
		}
		effective := have.Clone()
		if after != nil {
			if after.Epoch != page.State.Epoch || after.Revision != page.State.Revision || len(conflicts) > 0 {
				page.Reset = true
				return nil
			}
			for origin, checkpoint := range after.After {
				if page.Heads[origin].Stopped || actual[origin].Stopped || checkpoint.Seq < have[origin] || checkpoint.Base > have[origin] {
					page.Reset = true
					return nil
				}
				ids, err := q.ListDecisionOriginIDs(ctx, gen.ListDecisionOriginIDsParams{Origin: origin, FromSeq: checkpoint.Seq, ResultLimit: 1})
				if err != nil {
					return err
				}
				if len(ids) != 1 || ids[0].OriginSeq != checkpoint.Seq || ids[0].ID != checkpoint.ID {
					page.Reset = true
					return nil
				}
				effective[origin] = checkpoint.Seq
			}
		}
		page.Entries, page.More, err = domain.PageDecisionEntries(page.Heads.Vector(), stoppedAt, effective, maxEntries, maxBytes,
			func(origin string, from, before int64, limit int) ([]domain.DecisionEntry, error) {
				entries, err := q.ListDecisionEntriesForOriginAfter(ctx, gen.ListDecisionEntriesForOriginAfterParams{Origin: origin, AfterSeq: from, BeforeSeq: before, ResultLimit: int64(limit)})
				out := decisionEntriesFromGen(entries)
				for i := range out {
					out[i].WrittenAt = out[i].WrittenAt.UTC()
				}
				return out, err
			})
		return err
	})
	if err != nil {
		return domain.DecisionWaitSnapshot{}, err
	}
	version := s.decisionWaitVersion()
	page.State, page.Invalidated = version.State, version.Invalidated
	return page, nil
}

// DecisionWaitKnown verifies at most one page against held or archived canonical entries.
func (s *Store) DecisionWaitKnown(ctx context.Context, entries []domain.DecisionEntry) ([]bool, error) {
	if len(entries) > domain.MaxDecisionSyncPageEntries {
		return nil, errors.New("decision wait proof exceeds one page")
	}
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	check := func(entry domain.DecisionEntry) (bool, error) {
		rows, err := tx.QueryContext(ctx, `SELECT id,origin,origin_seq,stamp_wall,stamp_counter,call_id,kind,payload,written_at,author_kind,author_surface,author_session FROM decision_entries WHERE id=?
UNION ALL
SELECT id,origin,origin_seq,stamp_wall,stamp_counter,call_id,kind,payload,written_at,author_kind,author_surface,author_session FROM decision_entries_forked WHERE id=? LIMIT 2`, entry.ID, entry.ID)
		if err != nil {
			return false, err
		}
		defer func() { _ = rows.Close() }()
		found := false
		for rows.Next() {
			var row gen.DecisionEntry
			if err := rows.Scan(&row.ID, &row.Origin, &row.OriginSeq, &row.StampWall, &row.StampCounter, &row.CallID, &row.Kind, &row.Payload, &row.WrittenAt, &row.AuthorKind, &row.AuthorSurface, &row.AuthorSession); err != nil {
				return false, err
			}
			found = found || domain.SameDecisionEntry(entry, decisionEntryFromGen(row))
		}
		return found, rows.Err()
	}
	known := make([]bool, len(entries))
	for i, entry := range entries {
		known[i], err = check(entry)
		if err != nil {
			return nil, err
		}
	}
	return known, tx.Commit()
}
