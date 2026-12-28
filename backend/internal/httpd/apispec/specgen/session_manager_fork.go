package specgen

import (
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
)

func sessionManagerOperations() []operation {
	return []operation{{
		method: http.MethodPut, path: "/api/v1/sessions/{sessionId}/manager", id: "changeSessionManager", tag: "sessions",
		summary:    "Change which session a worker reports to; its waiting reports follow",
		pathParams: []any{controllers.SessionIDParam{}},
		reqBody:    controllers.ChangeSessionManagerRequest{},
		resps: []respUnit{
			{http.StatusOK, controllers.ChangeSessionManagerResponse{}},
			{http.StatusBadRequest, envelope.APIError{}},
			{http.StatusForbidden, envelope.APIError{}},
			{http.StatusNotFound, envelope.APIError{}},
			{http.StatusConflict, envelope.APIError{}},
			{http.StatusInternalServerError, envelope.APIError{}},
			{http.StatusNotImplemented, envelope.APIError{}},
		},
	}}
}
