package mcpserver

import (
	"strings"
	"testing"
)

func TestSessionSpawnNamesTheManagerOrStartsNothing(t *testing.T) {
	const current = `{"capabilities":["spawn-manager"]}`
	for name, tc := range map[string]struct {
		capabilities func() (int, string)
		spawn        func() (int, string)
		started      bool
		want         string
	}{
		"named":             {fixed(200, current), fixed(200, `{"session":{"id":"ao-9"}}`), true, `"managerSessionId":"ao-3"`},
		"refused":           {fixed(200, current), fixed(409, `{"code":"MANAGER_CLOSED","message":"Session ao-3 is closed. Name an open manager."}`), true, "Session ao-3 is closed. Name an open manager"},
		"older service":     {fixed(200, `{"capabilities":["automation-authored"]}`), nil, false, "too old for managerSessionId, so nothing was started"},
		"much older":        {fixed(404, `{"message":"not found"}`), nil, false, "too old for managerSessionId, so nothing was started"},
		"cannot be checked": {fixed(500, `{"message":"broken"}`), nil, false, "broken"},
	} {
		t.Run(name, func(t *testing.T) {
			routes := map[string]func() (int, string){
				"GET /api/v1/sessions/ao-1/conversation": fixed(200, bypassConversation),
				"GET /api/v1/sessions/ao-1":              fixed(200, `{"session":{"id":"ao-1","projectId":"proj"}}`),
				"GET /api/v1/coordination/capabilities":  tc.capabilities,
			}
			if tc.spawn != nil {
				routes["POST /api/v1/sessions"] = tc.spawn
			}
			daemon := startFakeDaemon(t, routes)
			text, isError := callTool(t, "session_spawn", map[string]any{"prompt": "fix it", "managerSessionId": "ao-3"})
			if isError != (name != "named") || !strings.Contains(text, tc.want) {
				t.Errorf("error %v, answer = %s", isError, text)
			}
			started := false
			for _, call := range daemon.seen() {
				if call.method == "POST" && call.path == "/api/v1/sessions" {
					started = true
					if !strings.Contains(call.body, `"managerSessionId":"ao-3"`) || !strings.Contains(call.body, `"parentSessionId":"ao-1"`) {
						t.Errorf("sent %s", call.body)
					}
				}
			}
			if started != tc.started {
				t.Errorf("start sent = %v, want %v", started, tc.started)
			}
		})
	}
}
