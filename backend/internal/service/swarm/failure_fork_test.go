package swarm_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

// The app's swarm-failure.test.ts holds its screens to the same list.
func TestFailureLineSaysWhatTheAppSays(t *testing.T) {
	raw, err := os.ReadFile("testdata/failure_lines.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, By, Stored, Line string
		Workers                *[]domain.SwarmWorker
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	failed := map[string]string{"worker": "worker storefront-12 failed: ", "backlog task": "backlog task task-9 failed: "}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			workers := []domain.SwarmWorker{
				{SessionID: "storefront-12", Name: "Update the notes tests"},
				{BacklogTaskID: "task-9", Name: "Update the notes tests"},
			}
			if tc.Workers != nil {
				workers = *tc.Workers
			}
			if got := swarm.FailureLine(domain.Swarm{Reason: failed[tc.By] + tc.Stored, Workers: workers}); got != tc.Line {
				t.Fatalf("line = %q, want %q", got, tc.Line)
			}
		})
	}
}
