package controllers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

type a2uiStub struct {
	*fakeConversationService
	input  chatsvc.A2UIInput
	result chatsvc.A2UIResult
	err    error
}

func (s *a2uiStub) PublishA2UI(_ context.Context, _ domain.SessionID, in chatsvc.A2UIInput) (chatsvc.A2UIResult, error) {
	s.input = in
	return s.result, s.err
}

func postA2UI(t *testing.T, url, body string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(url+"/api/v1/sessions/proj-1/a2ui", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestPublishA2UIRoute(t *testing.T) {
	stub := &a2uiStub{fakeConversationService: &fakeConversationService{},
		result: chatsvc.A2UIResult{ActivityID: "act-1", SurfaceID: "prs", Renamed: map[string]string{"a-b": "a_b"}}}
	srv := renderRouter(t, t.TempDir(), stub)

	status, out := postA2UI(t, srv.URL, `{"title":"PRs","messages":[{"version":"1.0","createSurface":{"surfaceId":"prs"}}]}`)
	if status != http.StatusCreated || out["activityId"] != "act-1" || out["surfaceId"] != "prs" {
		t.Fatalf("status=%d body=%v", status, out)
	}
	if stub.input.Title != "PRs" || !strings.Contains(string(stub.input.Messages), `"createSurface"`) {
		t.Fatalf("service got %+v", stub.input)
	}

	if status, _ := postA2UI(t, srv.URL, `{"title":"PRs"}`); status != http.StatusBadRequest {
		t.Fatalf("missing messages: status %d", status)
	}

	// The surface limit applies before the body is decoded.
	stub.input = chatsvc.A2UIInput{}
	huge := `{"title":"PRs","messages":[{"version":"1.0","createSurface":{"surfaceId":"` + strings.Repeat("a", 200<<10) + `"}}]}`
	if status, out := postA2UI(t, srv.URL, huge); status != http.StatusRequestEntityTooLarge || out["code"] != "A2UI_INVALID" || stub.input.Title != "" {
		t.Fatalf("oversized publish: status=%d body=%v reached service=%v", status, out, stub.input.Title != "")
	}

	for _, tc := range []struct {
		err  error
		code int
		want string
	}{
		{fmt.Errorf("%w: component \"go\" is a Button", chatsvc.ErrA2UIInvalid), http.StatusBadRequest, "A2UI_INVALID"},
		{chatsvc.ErrA2UIDisabled, http.StatusConflict, "A2UI_DISABLED"},
		{chatsvc.ErrA2UIHarness, http.StatusConflict, "A2UI_UNSUPPORTED_AGENT"},
		{chatsvc.ErrNoActiveTurn, http.StatusConflict, "A2UI_NO_ACTIVE_TURN"},
		{chatsvc.ErrNotChatMode, http.StatusConflict, "SESSION_MODE_MISMATCH"},
	} {
		stub.err = tc.err
		status, out := postA2UI(t, srv.URL, `{"title":"PRs","messages":[]}`)
		if status != tc.code || out["code"] != tc.want {
			t.Errorf("%v: status=%d body=%v, want %d %s", tc.err, status, out, tc.code, tc.want)
		}
	}
}
