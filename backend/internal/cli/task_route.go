package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const reportDeliveryPrefix = "report-batch:"

func (e apiResponseError) APIError() (int, string, string) {
	return e.StatusCode, e.ErrorBody.Code, e.ErrorBody.Message
}

type localDaemon struct {
	caller *http.Request
	root   http.Handler
}

func (d localDaemon) send(ctx context.Context, method, path string, payload []byte, headers map[string]string, _ time.Duration) (*http.Response, error) {
	target, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	req := d.caller.Clone(context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil)))
	req.Method, req.URL, req.RequestURI = method, target, target.RequestURI()
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(payload)), int64(len(payload))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	d.root.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func daemonTaskStatus(r *http.Request, root http.Handler, sessionID, turn string, ledger domain.StaffingReader, queue domain.QueuedWorkReader, turnless domain.TurnlessWorkReader) (domain.TaskStatus, error) {
	c := &commandContext{deps: Deps{Now: time.Now}, local: &localDaemon{caller: r, root: root}, ledger: ledger, queue: queue, turnless: turnless}
	ctx := r.Context()
	if domain.IsWorkerRead(ctx) {
		return c.workerStatus(ctx, sessionID)
	}
	id := taskID{session: sessionID, strict: true}
	switch turn {
	case "first":
	case "", "latest":
		path := "sessions/" + url.PathEscape(sessionID) + "/conversation"
		var conv taskConversation
		if err := c.getJSON(ctx, path, &conv); err != nil {
			return domain.TaskStatus{}, err
		}
		latest := func() (string, error) {
			if err := c.readStaffing(ctx, &conv); err != nil && !refusedByGrant(err) {
				return "", err
			}
			return conv.latestTaskTurn(), nil
		}
		goal, err := latest()
		if err != nil {
			return domain.TaskStatus{}, err
		}
		for page := 0; goal == "" && page < taskHistoryPageLimit && conv.HasMoreBefore && conv.OldestSequence > 0; page++ {
			var older taskConversation
			if err := c.getJSON(ctx, path+"?beforeSequence="+strconv.FormatInt(conv.OldestSequence, 10), &older); err != nil {
				return domain.TaskStatus{}, err
			}
			if older.OldestSequence <= 0 || older.OldestSequence >= conv.OldestSequence {
				break
			}
			conv.prepend(older)
			if goal, err = latest(); err != nil {
				return domain.TaskStatus{}, err
			}
		}
		id.turn = goal
		id.latest = id.turn == ""
	default:
		id.turn = turn
	}
	if _, terminal := id.terminalSince(); terminal {
		return domain.TaskStatus{}, apiResponseError{StatusCode: http.StatusConflict, ErrorBody: apiError{Code: "SESSION_MODE_MISMATCH", Message: fmt.Sprintf("task %s runs in a terminal session; task status needs a Chat session", id)}}
	}
	obs := c.observeTask(ctx, id)
	res := obs.result
	switch {
	case obs.readFailed || refusedByGrant(res.cause):
		if res.cause != nil {
			return domain.TaskStatus{}, res.cause
		}
		return domain.TaskStatus{}, errors.New(res.Reason)
	case res.sess != nil && res.sess.Mode == "tui":
		return domain.TaskStatus{}, apiResponseError{StatusCode: http.StatusConflict, ErrorBody: apiError{Code: "SESSION_MODE_MISMATCH", Message: fmt.Sprintf("session %s is a terminal session; task status needs a Chat session", sessionID)}}
	case obs.unsupported != nil:
		return domain.TaskStatus{}, apiResponseError{StatusCode: http.StatusNotImplemented, ErrorBody: apiError{Code: "TASK_STATUS_UNSUPPORTED", Message: obs.unsupported.Error()}}
	}
	out := domain.TaskStatus{Status: res.Status, TaskID: res.TaskID, SessionIDs: res.SessionIDs, Reason: res.Reason, Fix: res.Fix,
		Phase: obs.phase, TurnID: obs.turnID, Turns: obs.turns, Harness: obs.harness}
	if res.sess != nil {
		out.URL = res.sess.URL
	}
	if res.Status == taskStatusDone {
		out.Reply = res.reply
	}
	return out, nil
}

func (conv *taskConversation) latestTaskTurn() string {
	latest := ""
	for i := len(conv.Turns) - 1; i >= 0; i-- {
		if !conv.isGoalTurn(i) {
			continue
		}
		if conv.Turns[i].State == "running" {
			return conv.Turns[i].ID
		}
		if latest == "" {
			latest = conv.Turns[i].ID
		}
	}
	// No goal's own turn runs: a late answer may still be acted on for one.
	if goal, ok := conv.answeredGoal(); ok && conv.isGoalTurn(goal) {
		return conv.Turns[goal].ID
	}
	return latest
}

// isGoalTurn reports a turn that was not sent only worker reports and answers.
// A retry is judged by the turn it retried.
func (conv *taskConversation) isGoalTurn(i int) bool {
	sent := conv.unretried(conv.Turns[i].ID)
	notAGoal, asked := true, false
	for _, msg := range conv.Messages {
		if msg.TurnID == sent && msg.Role == "user" {
			asked = true
			notAGoal = notAGoal && (strings.HasPrefix(msg.ClientMessageID, reportDeliveryPrefix) || conv.isAnswer(msg))
		}
	}
	return !asked || !notAGoal
}

func (c *commandContext) observeTaskRoute(ctx context.Context, id taskID) (taskObservation, bool) {
	turn := id.turn
	switch {
	case turn == "" && id.latest:
		turn = "latest"
	case turn == "":
		turn = "first"
	}
	var got struct {
		Status     string   `json:"status"`
		TaskID     string   `json:"taskId"`
		SessionIDs []string `json:"sessionIds"`
		Reason     string   `json:"reason"`
		Fix        string   `json:"fix"`
		Reply      string   `json:"reply"`
		URL        string   `json:"url"`
		Phase      string   `json:"phase"`
		TurnID     string   `json:"turnId"`
		Harness    string   `json:"harness"`
	}
	err := c.getJSON(ctx, "sessions/"+url.PathEscape(id.session)+"/task?"+url.Values{"turn": {turn}}.Encode(), &got)
	var apiErr apiResponseError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound && apiErr.ErrorBody.Code == "ROUTE_NOT_FOUND" {
		c.noTaskRoute = true
	}
	c.routeErr = nil
	if err != nil {
		if !hostLacksRoute(err) {
			c.routeErr = err
		}
		return taskObservation{}, false
	}
	res := taskResult{Status: got.Status, TaskID: got.TaskID, SessionIDs: got.SessionIDs, Reason: got.Reason, Fix: got.Fix,
		phase: got.Phase, reply: got.Reply, sess: &taskSession{ID: id.session, URL: got.URL, Harness: got.Harness}}
	return taskObservation{result: res, harness: got.Harness, phase: got.Phase, turnID: got.TurnID}, true
}
