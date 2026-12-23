package httpd

import (
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestWorkerGuardOpensOnlyTheSessionStartForASubagentBody(t *testing.T) {
	h := guardedRouter(domain.OrchestratorModeV2, true)
	param := regexp.MustCompile(`\{[^}]+\}`)
	guarded := slices.Concat(
		slices.Collect(maps.Keys(orchestratorOnlyRoutes)),
		slices.Collect(maps.Keys(projectAdminRoutes)),
		slices.Collect(maps.Keys(userSettingRoutes)),
	)
	for _, route := range guarded {
		method, pattern, _ := strings.Cut(route, " ")
		want := http.StatusForbidden
		if route == "POST /api/v1/sessions" {
			want = http.StatusOK
		}
		rec := guardedCall(t, h, method, param.ReplaceAllString(pattern, "x"), "ao-2", `{"kind":"subagent","prompt":"x"}`)
		if rec.Code != want {
			t.Errorf("%s with a subagent body from a worker = %d, want %d", route, rec.Code, want)
		}
	}
}
