package cli

import (
	"reflect"
	"testing"
)

// A goal queued behind a running turn and then sent now has no turn of its own:
// the reply leaves its turn out and keeps only the steer note on the turn that
// took it. The goal is followed through that turn.
func TestTaskStatusFollowsAGoalSentNowIntoTheRunningTurn(t *testing.T) {
	const (
		session = `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`
		note    = `{"turnId":"t1","sequence":5,"activityKind":"system","status":"completed","detail":{"event":"steer","sourceTurnId":"t2","clientMessageId":"ao-task-goal"}}`
		before  = `{"turnId":"t1","sequence":3,"activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}}`
		after   = `{"turnId":"t1","sequence":7,"activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-5"}}`
	)
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, session)

	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200,
		`{"turns":[{"id":"t1","state":"running"}],"activities":[`+note+`]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if res := decodeTaskResult(t, out); res["status"] != taskStatusRunning {
		t.Fatalf("while the turn runs: %v (%v)", res, err)
	}

	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200,
		`{"turns":[{"id":"t1","state":"completed"}],"activities":[`+before+`,`+note+`,`+after+`]}`)
	d.set("GET /api/v1/sessions/repo-5", 200, `{"session":{"id":"repo-5","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`)
	d.set("GET /api/v1/sessions/repo-5/conversation", 200, `{"turns":[{"id":"w1","state":"completed"}]}`)
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orchestrator:t2", "--json")
	if err != nil {
		t.Fatalf("wait: %v\n%s", err, out)
	}
	res := decodeTaskResult(t, out)
	// What the turn started before the goal reached it is the earlier goal's.
	if want := []any{"repo-orchestrator", "repo-5"}; res["status"] != taskStatusDone || !reflect.DeepEqual(res["sessionIds"], want) {
		t.Fatalf("after the turn ended: %v, want done with sessions %v", res, want)
	}
}
