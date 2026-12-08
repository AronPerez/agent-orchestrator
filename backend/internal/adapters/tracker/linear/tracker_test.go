package linear

import (
	"context"
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The answers below are made up, in the shape Linear's MCP tools reply with.
type fakeCaller struct {
	project string
	reply   string
	err     error
	tool    string
	args    map[string]any
}

func (f *fakeCaller) CallPreset(_ context.Context, project, preset, tool string, args map[string]any) (string, error) {
	f.project = project
	if preset != "linear" {
		return "", errors.New("wrong preset " + preset)
	}
	f.tool, f.args = tool, args
	return f.reply, f.err
}

func TestListReturnsOpenIssuesWithTheirPriority(t *testing.T) {
	caller := &fakeCaller{reply: `{"issues":[
		{"id":"ABC-1","title":"Urgent one","url":"https://linear.app/x/issue/ABC-1","priority":{"value":1,"name":"Urgent"},"statusType":"started","labels":["Bug"],"assignee":"Dev"},
		{"id":"ABC-2","title":"No priority","url":"u","priority":{"value":0,"name":"No priority"},"statusType":"backlog","labels":[]},
		{"id":"ABC-3","title":"Done","statusType":"completed"},
		{"id":"ABC-4","title":"Dropped","statusType":"canceled"}
	],"hasNextPage":false}`}

	got, err := New(caller).List(context.Background(), domain.TrackerRepo{Provider: domain.TrackerProviderLinear, Native: "ABC", Project: "shop"},
		domain.ListFilter{State: domain.ListOpen, Assignee: "me", Labels: []string{"Bug"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if caller.project != "shop" || caller.tool != "list_issues" || caller.args["team"] != "ABC" || caller.args["assignee"] != "me" || caller.args["label"] != "Bug" {
		t.Fatalf("call = %s %v", caller.tool, caller.args)
	}
	if len(got) != 2 {
		t.Fatalf("issues = %+v, want the two open ones", got)
	}
	first := got[0]
	if first.ID != (domain.TrackerID{Provider: domain.TrackerProviderLinear, Native: "ABC-1"}) || first.Priority != "urgent" || first.State != domain.IssueInProgress || first.Assignees[0] != "Dev" {
		t.Fatalf("first = %+v", first)
	}
	if got[1].Priority != "" || got[1].State != domain.IssueOpen || len(got[1].Assignees) != 0 {
		t.Fatalf("second = %+v", got[1])
	}
}

func TestGetReadsOneIssueWithItsText(t *testing.T) {
	caller := &fakeCaller{reply: `{"id":"ABC-7","title":"Fix it","description":"The details","url":"u","priority":{"value":3},"statusType":"unstarted","labels":["Bug"]}`}
	got, err := New(caller).Get(context.Background(), domain.TrackerID{Provider: domain.TrackerProviderLinear, Native: "ABC-7", Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if caller.project != "shop" || caller.tool != "get_issue" || caller.args["id"] != "ABC-7" || got.Body != "The details" || got.Priority != "normal" {
		t.Fatalf("call = %s %v; issue = %+v", caller.tool, caller.args, got)
	}
}

func TestUnreadableAnswersAreErrors(t *testing.T) {
	for _, reply := range []string{"not json", `{}`} {
		if _, err := New(&fakeCaller{reply: reply}).Get(context.Background(), domain.TrackerID{Native: "ABC-7"}); err == nil {
			t.Errorf("Get(%q) = nil error", reply)
		}
	}
	if _, err := New(&fakeCaller{reply: "Entity not found"}).List(context.Background(), domain.TrackerRepo{}, domain.ListFilter{}); err == nil {
		t.Error("List of a non-JSON answer = nil error")
	}
}
