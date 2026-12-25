package swarm_test

import (
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func code(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func (w *world) page(filter domain.SwarmFilter, cursor string) domain.SwarmPage {
	w.t.Helper()
	got, err := w.svc.List(w.ctx, "", filter, cursor)
	w.must(err)
	return got
}

// turns lists the goals a filter selects, by their turn, in list order.
func (w *world) turns(filter domain.SwarmFilter) []string {
	w.t.Helper()
	got := []string{}
	for _, s := range w.page(filter, "").Swarms {
		got = append(got, s.TurnID)
	}
	return got
}

func TestSwarmsAreSearchedByWhatTheyShow(t *testing.T) {
	w := newWorld(t)
	w.must(w.store.UpsertProject(w.ctx, domain.ProjectRecord{ID: "other", Path: t.TempDir(), DisplayName: "Checkout app", RegisteredAt: w.clock}))
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "invoice builder")
	far := w.session("other", domain.KindOrchestrator, "far boss")

	w.goal(boss, "built", domain.ConversationMessage{Text: "Add 50% Off labels"})
	w.run("built")
	w.answer("built", "The labels are in")
	_, _, err := w.store.AddSessionArtifacts(w.ctx, builder, []domain.SessionArtifactRegistration{{Path: "price_list.csv"}}, w.tick())
	w.must(err)
	w.store.prs[builder] = []domain.PullRequest{{URL: "https://example.test/pr/1", Number: 1, Title: "Round the totals"}}
	w.reader.goals[boss] = status("done", "built", boss, builder)
	w.reader.workers[builder] = status("done", "built", builder)
	w.sweep()
	w.goal(far, "far", domain.ConversationMessage{Text: "Add 50 offers"})

	for query, want := range map[string][]string{
		"off LABELS": {"built"}, // the goal, whatever the case
		"are in":     {"built"}, // the answer
		"checkout":   {"far"},   // the project's name
		"oice build": {"built"}, // a worker's name
		"price_list": {"built"}, // a file's name
		"the totals": {"built"}, // a pull request's title
		"50%":        {"built"}, // not a pattern
		"e_l":        {"built"},
		"5_":         {},
		"sessionId":  {}, // a key of the stored workers, not a value
		"finished":   {}, // a state, not text a person searches
	} {
		page := w.page(domain.SwarmFilter{Query: query}, "")
		if got := w.turns(domain.SwarmFilter{Query: query}); !slices.Equal(got, want) || page.Total != int64(len(want)) {
			t.Errorf("q=%q = %v (total %d), want %v", query, got, page.Total, want)
		}
	}
}

func TestSwarmPagesNeitherSkipNorRepeatEqualTimes(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	at := w.clock
	for _, turn := range []string{"a", "b", "c"} {
		w.clock = at
		w.goal(boss, turn, domain.ConversationMessage{})
	}
	w.goal(boss, "newest", domain.ConversationMessage{})

	var seen []string
	cursor := ""
	for range 5 {
		page := w.page(domain.SwarmFilter{Limit: 2}, cursor)
		if page.Total != 4 {
			t.Fatalf("total = %d", page.Total)
		}
		for _, s := range page.Swarms {
			seen = append(seen, s.TurnID)
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	if len(seen) != 4 || seen[0] != "newest" || cursor != "" {
		t.Fatalf("paged %v, next %q", seen, cursor)
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"a", "b", "c", "newest"}) {
		t.Fatalf("paged %v", seen)
	}
	if page := w.page(domain.SwarmFilter{Limit: 4}, ""); page.NextCursor != "" {
		t.Fatalf("a full last page offers %q", page.NextCursor)
	}
	_, err := w.svc.List(w.ctx, "", domain.SwarmFilter{}, "not-a-cursor")
	if code(err) != "INVALID_SWARM_CURSOR" {
		t.Fatalf("a made-up cursor = %v", err)
	}
}

func TestActiveSwarmsAndTheSwarmOfAWorker(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	busy := w.session("shop", domain.KindWorker, "busy")
	idle := w.session("shop", domain.KindWorker, "idle")
	peer := w.session("shop", domain.KindWorker, "peer")

	w.goal(boss, "ended", domain.ConversationMessage{})
	w.run("ended")
	w.work(busy, boss, "slow")
	w.work(peer, boss, "asked")
	w.reader.goals[boss] = failed("ended", "gave up", boss, busy)
	w.reader.workers[busy] = status("running", "slow", busy)
	w.sweep()
	w.settle("ended", domain.TurnStateFailed)
	// Another manager, so the fake reader keeps giving the first goal its own answer.
	other := w.session("shop", domain.KindOrchestrator, "other boss")
	w.goal(other, "finished", domain.ConversationMessage{})
	w.run("finished")
	w.settle("finished", domain.TurnStateCompleted)
	w.reader.goals[other] = status("done", "finished", other, idle)
	w.reader.workers[idle] = status("done", "finished", idle)
	w.sweepToEnd()
	w.goal(boss, "open", domain.ConversationMessage{})

	if got := w.turns(domain.SwarmFilter{State: domain.SwarmActive}); !slices.Equal(got, []string{"open", "ended"}) {
		t.Fatalf("active = %v", got)
	}
	for worker, want := range map[domain.SessionID][]string{busy: {"ended"}, idle: {"finished"}, peer: {}, boss: {}} {
		if got := w.turns(domain.SwarmFilter{WorkerSessionID: worker}); !slices.Equal(got, want) {
			t.Errorf("the swarm of %s = %v, want %v", worker, got, want)
		}
	}
}

func TestOneSwarmIsReadOnlyByItsProject(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	outsider := w.session("other", domain.KindWorker, "outsider")
	w.goal(boss, "goal", domain.ConversationMessage{})
	id := w.only().ID

	for _, tc := range []struct {
		caller  domain.SessionID
		project domain.ProjectID
		id      string
		found   bool
	}{
		{id: id, found: true},
		{caller: boss, id: id, found: true},
		{project: "shop", id: id, found: true},
		{project: "other", id: id},
		{caller: outsider, id: id},
		{caller: "no-such-session", id: id},
		{id: "swarm-unknown"},
	} {
		got, err := w.svc.Get(w.ctx, tc.caller, tc.project, tc.id)
		if tc.found {
			if err != nil || got.ID != id {
				t.Errorf("%+v = %q, %v", tc, got.ID, err)
			}
			continue
		}
		if code(err) != "SWARM_NOT_FOUND" {
			t.Errorf("%+v = %v", tc, err)
		}
	}
}

func TestAWorkersTimesComeFromItsSessionAndTurns(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	peer := w.session("shop", domain.KindWorker, "peer")
	builder := w.session("shop", domain.KindWorker, "builder")
	rec, _, err := w.store.GetSession(w.ctx, builder)
	w.must(err)
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.work(builder, boss, "build")
	w.work(peer, boss, "asked")
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	worker := func(name string) domain.SwarmWorker {
		t.Helper()
		w.sweep()
		for _, got := range w.only().Workers {
			if got.Name == name {
				return got
			}
		}
		t.Fatalf("no worker %s in %+v", name, w.only().Workers)
		return domain.SwarmWorker{}
	}
	if got := worker("builder"); got.StartedAt == nil || !got.StartedAt.Equal(rec.CreatedAt) || got.EndedAt != nil {
		t.Fatalf("while working = %v %v", got.StartedAt, got.EndedAt)
	}
	if got := worker("peer"); !got.Reused || got.StartedAt != nil || got.EndedAt != nil {
		t.Fatalf("reused = %+v", got)
	}

	ended := w.settle("build", domain.TurnStateFailed)
	w.settle("goal", domain.TurnStateCompleted)
	w.reader.goals[boss] = failed("goal", "worker failed", boss, builder)
	w.reader.workers[builder] = status("failed", "build", builder)
	w.clock = w.clock.Add(10 * time.Minute)
	if got := worker("builder"); got.EndedAt == nil || !got.EndedAt.Equal(ended) {
		t.Fatalf("after its turn = %v, want %v", got.EndedAt, ended)
	}

	w.retry(builder, "again", "build")
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.reader.workers[builder] = status("running", "again", builder)
	if got := worker("builder"); got.EndedAt != nil {
		t.Fatalf("after the retry = %v", got.EndedAt)
	}
}
