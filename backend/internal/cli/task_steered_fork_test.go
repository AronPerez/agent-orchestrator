package cli

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Goal t2 queued behind goal t1 and was then sent now, so t1's turn took it:
// the reply leaves t2 out and keeps only the steer note on t1. These are what
// that turn carries, and what it started before and after the note.
const (
	sentNowNote   = `{"turnId":"t1","sequence":5,"createdAt":"2026-01-02T03:00:05Z","activityKind":"system","status":"completed","detail":{"event":"steer","sourceTurnId":"t2","clientMessageId":"ao-task-goal"}}`
	spawnedBefore = `{"turnId":"t1","sequence":3,"createdAt":"2026-01-02T03:00:03Z","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}}`
	spawnedAfter  = `{"turnId":"t1","sequence":7,"createdAt":"2026-01-02T03:00:07Z","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-5"}}`
)

func sentNowDaemon(t *testing.T, turnState string, activities ...string) *taskDaemon {
	t.Helper()
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200,
		`{"turns":[{"id":"t1","state":"`+turnState+`"}],"activities":[`+strings.Join(activities, ",")+`]}`)
	for _, worker := range []string{"repo-4", "repo-5"} {
		d.set("GET /api/v1/sessions/"+worker, 200, `{"session":{"id":"`+worker+`","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`)
		d.set("GET /api/v1/sessions/"+worker+"/conversation", 200, `{"turns":[{"id":"w1","state":"completed"}]}`)
	}
	return d
}

func goalStatus(t *testing.T, turn string) map[string]any {
	t.Helper()
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:"+turn, "--json")
	return decodeTaskResult(t, out)
}

func TestTaskStatusFollowsAGoalSentNowIntoTheRunningTurn(t *testing.T) {
	sentNowDaemon(t, "running", sentNowNote)
	if res := goalStatus(t, "t2"); res["status"] != taskStatusRunning {
		t.Fatalf("while the turn runs: %v", res)
	}

	sentNowDaemon(t, "completed", spawnedBefore, sentNowNote, spawnedAfter)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orchestrator:t2", "--json")
	if err != nil {
		t.Fatalf("wait: %v\n%s", err, out)
	}
	res := decodeTaskResult(t, out)
	// What the turn started before the goal reached it is the earlier goal's.
	if want := []any{"repo-orchestrator", "repo-5"}; res["status"] != taskStatusDone || !reflect.DeepEqual(res["sessionIds"], want) {
		t.Fatalf("after the turn ended: %v, want done with sessions %v", res, want)
	}
}

// The earlier goal owns the turn, so it keeps reading everything the turn did:
// a worker started after the goal was sent into it shows under both.
func TestAGoalSentNowDoesNotChangeWhatTheEarlierGoalReads(t *testing.T) {
	sentNowDaemon(t, "completed", spawnedBefore, spawnedAfter)
	alone := goalStatus(t, "t1")
	sentNowDaemon(t, "completed", spawnedBefore, sentNowNote, spawnedAfter)
	joined := goalStatus(t, "t1")
	want := []any{"repo-orchestrator", "repo-4", "repo-5"}
	if !reflect.DeepEqual(joined, alone) || !reflect.DeepEqual(joined["sessionIds"], want) {
		t.Fatalf("earlier goal = %v, alone = %v, want the same with sessions %v", joined, alone, want)
	}
}

// Queued starts name the turn that asked for them, so only their time says
// whether that was before the goal reached the turn.
func TestAGoalSentNowOwnsOnlyTheStartsQueuedAfterIt(t *testing.T) {
	queued := func(status, at string) string {
		return `{"tasks":[{"id":"bt-1","originTurnId":"t1","status":"` + status + `","errorMessage":"no slot","createdAt":"2026-01-02T03:00:` + at + `Z"}]}`
	}
	for _, tc := range []struct {
		name, backlog  string
		earlier, joins string
	}{
		{"failed before it", queued("failed", "02.5"), taskStatusFailed, taskStatusDone},
		{"still waiting from before it", queued("queued", "02.5"), taskStatusRunning, taskStatusDone},
		{"failed after it", queued("failed", "09.5"), taskStatusFailed, taskStatusFailed},
		{"waiting from after it", queued("queued", "09.5"), taskStatusRunning, taskStatusRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := sentNowDaemon(t, "completed", sentNowNote)
			d.set("GET /api/v1/backlog", 200, tc.backlog)
			if res := goalStatus(t, "t1"); res["status"] != tc.earlier {
				t.Errorf("earlier goal = %v, want %s", res, tc.earlier)
			}
			if res := goalStatus(t, "t2"); res["status"] != tc.joins {
				t.Errorf("goal sent now = %v, want %s", res, tc.joins)
			}
		})
	}
}

// A token caller may not list the backlog: the service reads it, and the cut by
// time holds there too.
func TestAGoalSentNowCutsEarlierStartsForATokenCaller(t *testing.T) {
	at := func(second int) time.Time { return time.Date(2026, 1, 2, 3, 0, second, 0, time.UTC) }
	before, after := goalQueueTask(domain.BacklogFailed, "repo", ""), goalQueueTask(domain.BacklogQueued, "repo", "")
	before.CreatedAt, after.CreatedAt = at(2), at(9)
	for _, tc := range []struct {
		queued []domain.BacklogTask
		want   string
	}{
		{[]domain.BacklogTask{before}, taskStatusDone},
		{[]domain.BacklogTask{before, after}, taskStatusRunning},
	} {
		d := tokenGoalDaemon(t)
		d.queue = func(context.Context, []string) ([]domain.BacklogTask, error) { return slices.Clone(tc.queued), nil }
		d.set("GET /api/v1/sessions/repo-orch/conversation", 200, `{"turns":[{"id":"t1","state":"completed"}],"activities":[`+sentNowNote+`]}`)
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t2", "--json")
		if res := decodeTaskResult(t, out); res["status"] != tc.want {
			t.Fatalf("%d queued: %v, want %s", len(tc.queued), res, tc.want)
		}
		requireStatusOnly(t, out)
	}
}

// A message steered straight into a turn leaves a note that names no turn of
// its own. It takes no turn in, so a lookup with no turn id reads as before.
func TestADirectSteerNoteTakesNoTurnIn(t *testing.T) {
	conv := decodeTaskConversation(t, `{"turns":[{"id":"t1","state":"running"}],"activities":[`+spawnedBefore+`,
		{"turnId":"t1","sequence":5,"activityKind":"system","status":"completed","detail":{"event":"steer"}}]}`)
	if got := conv.findTurn(""); got != -1 {
		t.Errorf("turn found for no turn id = %d, want -1", got)
	}
	got := evaluateTaskTurn(taskSession{ID: "repo-orchestrator", Mode: "chat", ProvisionState: "ready"}, conv, "", false)
	if want := []string{"repo-4"}; !slices.Equal(got.spawned, want) {
		t.Errorf("spawned = %v, want %v", got.spawned, want)
	}
}
