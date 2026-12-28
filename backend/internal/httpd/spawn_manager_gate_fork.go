package httpd

import (
	"net/http"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
)

// checkGrant holds a request to grant: its project, then the project of the
// manager it names for a new worker. A manager outside the grant's projects is
// refused like one that does not exist, so a limited caller cannot tell them apart.
func (g *accessGate) checkGrant(r *http.Request, action access.Action, grant *access.Grant, project string, known bool) (*access.Refusal, error) {
	if refusal := grant.Check(action, project, known); refusal != nil || len(grant.Projects) == 0 || action.Project != access.ProjectBody {
		return refusal, nil
	}
	manager, err := bodyField(r, "managerSessionId")
	manager = strings.TrimSpace(manager)
	if err != nil || manager == "" {
		return nil, err
	}
	managerProject, _ := g.sessionProject(r.Context(), manager)
	return grant.Check(action, managerProject, true), nil
}
