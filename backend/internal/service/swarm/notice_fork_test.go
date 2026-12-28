package swarm_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

// notices are what the bell holds, oldest first.
func (w *world) notices() []domain.NotificationRecord {
	w.t.Helper()
	got, err := w.store.ListNotifications(w.ctx, domain.NotificationListAll, time.Time{}, "", 100, "")
	w.must(err)
	slices.Reverse(got)
	return got
}

// endGoal ends the goal's turn and the swarm with it.
func (w *world) endGoal(boss domain.SessionID, turn string, sessions ...domain.SessionID) time.Time {
	w.t.Helper()
	ended := w.settle(turn, domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", turn, append([]domain.SessionID{boss}, sessions...)...)
	w.sweepToEnd()
	return ended
}

func openSwarmFor(t *testing.T, msg domain.ConversationMessage) (*world, domain.SessionID) {
	t.Helper()
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", msg)
	w.run("goal")
	w.reader.goals[boss] = status("running", "goal", boss)
	w.sweep()
	return w, boss
}

func TestAnEndedSwarmRaisesOneNotice(t *testing.T) {
	w, boss := openSwarmFor(t, domain.ConversationMessage{
		Text: "Check the gift order return window.\n\nRequested workers (you may change them):\n1. Codex: delivery dates",
	})
	if got := w.notices(); len(got) != 0 {
		t.Fatalf("notices while open = %+v", got)
	}

	w.answer("goal", "Gift orders use the delivery date.\n\nA split delivery gives each item its own window.")
	ended := w.endGoal(boss, "goal")
	w.clock = w.clock.Add(time.Hour)
	w.restart()
	w.sweep()

	got := w.notices()
	if len(got) != 1 {
		t.Fatalf("notices = %+v, want one", got)
	}
	n := got[0]
	if n.Type != domain.NotificationSwarmEnded || n.SwarmID != w.only().ID || n.SwarmState != domain.SwarmDone ||
		n.SessionID != boss || n.ProjectID != "shop" || n.Status != domain.NotificationUnread || !n.CreatedAt.Equal(ended) {
		t.Fatalf("notice = %+v, ended %s", n, ended)
	}
	if n.Title != "Check the gift order return window." {
		t.Fatalf("title = %q", n.Title)
	}
	if want := "Finished\nGift orders use the delivery date. A split delivery gives each item its own window."; n.Body != want {
		t.Fatalf("body = %q, want %q", n.Body, want)
	}
}

func TestASwarmAnAgentAskedForRaisesNoNotice(t *testing.T) {
	for name, asked := range map[string]func(manager domain.SessionID) domain.ConversationMessage{
		"a session here": func(manager domain.SessionID) domain.ConversationMessage {
			return domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(manager), SenderDisplayName: "release manager"}
		},
		// Its session id means nothing here, so only the origin tells.
		"a session elsewhere, or an access token": func(domain.SessionID) domain.ConversationMessage {
			return domain.ConversationMessage{Origin: domain.MessageOriginAutomation}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			boss := w.session("shop", domain.KindOrchestrator, "boss")
			manager := w.session("shop", domain.KindWorker, "release manager")
			w.goal(boss, "goal", asked(manager))
			w.run("goal")
			w.endGoal(boss, "goal")

			if got := w.only(); got.State != domain.SwarmDone {
				t.Fatalf("swarm = %+v", got)
			}
			if got := w.notices(); len(got) != 0 {
				t.Fatalf("notices = %+v", got)
			}
		})
	}
}

func TestANoticeNamesAWorkersFileBeforeTheReply(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	older := w.session("shop", domain.KindWorker, "older")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	for session, path := range map[domain.SessionID]string{older: "last-week.csv", builder: "return-window.csv"} {
		_, _, err := w.store.AddSessionArtifacts(w.ctx, session, []domain.SessionArtifactRegistration{{Path: path}}, w.tick())
		w.must(err)
	}
	w.work(older, boss, "help")
	w.work(builder, boss, "build")
	w.settle("help", domain.TurnStateCompleted)
	w.settle("build", domain.TurnStateCompleted)
	w.answer("goal", "Done.")
	w.reader.workers[builder] = status("done", "build", builder)
	w.endGoal(boss, "goal", builder)

	got := w.notices()
	if len(got) != 1 || got[0].Body != "Finished\nreturn-window.csv" {
		t.Fatalf("notices = %+v, swarm = %+v", got, w.only())
	}
}

func TestANoticeNamesTheWorkerThatFailedInPlainWords(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "Update the notes tests", boss)
	w.work(builder, boss, "build")
	w.settle("build", domain.TurnStateFailed)
	stall := `ACP session/prompt: {"code":-32603,"message":"provider stopped responding: no ACP output for 15m0s; failing the stalled prompt"}`
	w.reader.workers[builder] = failed("build", stall, builder)
	w.settle("goal", domain.TurnStateCompleted)
	stored := "worker " + string(builder) + " failed: " + stall
	w.reader.goals[boss] = failed("goal", stored, boss, builder)
	w.sweepToEnd()

	got := w.notices()
	if want := "Failed\nUpdate the notes tests: stopped responding. Nothing came from it for 15 minutes."; len(got) != 1 || got[0].Body != want {
		t.Fatalf("notices = %+v, want body %q", got, want)
	}
	if kept := w.only().Reason; kept != stored {
		t.Fatalf("stored reason = %q, want %q", kept, stored)
	}
}

func TestANoticeSaysHowTheSwarmEnded(t *testing.T) {
	long := strings.Repeat("word ", 80)
	for _, tc := range []struct {
		name  string
		goal  string
		end   func(w *world, boss domain.SessionID)
		state domain.SwarmState
		title string
		body  string
		gone  bool
	}{
		{
			name: "failed with a reason",
			end: func(w *world, boss domain.SessionID) {
				w.settle("goal", domain.TurnStateFailed)
				w.reader.goals[boss] = failed("goal", "The connection ended before the checks reported back.", boss)
				w.sweep()
			},
			state: domain.SwarmFailed, title: "do goal", body: "Failed\nThe connection ended before the checks reported back.",
		},
		{
			name: "failed with an error no plain line covers, after a reply",
			end: func(w *world, boss domain.SessionID) {
				w.answer("goal", "I gave this to two workers.")
				w.settle("goal", domain.TurnStateFailed)
				w.reader.goals[boss] = failed("goal", `ACP session/prompt: {"code":-32603,"message":"Internal error"}`, boss)
				w.sweep()
			},
			state: domain.SwarmFailed, title: "do goal", body: "Failed",
		},
		{
			name: "failed without a reason, after a reply",
			end: func(w *world, boss domain.SessionID) {
				w.answer("goal", "I gave this to two workers.")
				w.settle("goal", domain.TurnStateFailed)
				w.reader.goals[boss] = failed("goal", "", boss)
				w.sweep()
			},
			state: domain.SwarmFailed, title: "do goal", body: "Failed\nI gave this to two workers.",
		},
		{
			name: "stopped with nothing to say",
			end: func(w *world, boss domain.SessionID) {
				w.svc.Press(w.ctx, "", boss, swarm.Press{})
				w.settle("goal", domain.TurnStateInterrupted)
				w.reader.goals[boss] = failed("goal", "interrupted", boss)
				w.sweep()
			},
			state: domain.SwarmStopped, title: "do goal", body: "Stopped",
		},
		{
			name: "its session was deleted",
			end: func(w *world, boss domain.SessionID) {
				w.reader.gone[boss], w.store.deleted[boss] = true, true
				w.clock = w.clock.Add(10 * time.Minute)
				w.sweep()
			},
			state: domain.SwarmFailed, title: "do goal", body: "Failed\nSession deleted", gone: true,
		},
		{
			name: "a long reply is cut",
			end: func(w *world, boss domain.SessionID) {
				w.answer("goal", long)
				w.endGoal(boss, "goal")
			},
			state: domain.SwarmDone, title: "do goal", body: "Finished\n" + long[:159] + "…",
		},
		{
			name: "a goal that was only a picture",
			goal: "Attached images (read these files in the workspace for visual context):\n- .ao/attachments/image-1.png",
			end: func(w *world, boss domain.SessionID) {
				w.endGoal(boss, "goal")
			},
			state: domain.SwarmDone, title: "Finished", body: "Finished",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, boss := openSwarmFor(t, domain.ConversationMessage{Text: tc.goal})
			tc.end(w, boss)

			got := w.notices()
			if len(got) != 1 {
				t.Fatalf("notices = %+v, swarm = %+v", got, w.only())
			}
			session := boss
			if tc.gone {
				session = ""
			}
			if n := got[0]; n.SwarmState != tc.state || n.Title != tc.title || n.Body != tc.body || n.SessionID != session {
				t.Fatalf("notice = %q %q %q in %q", n.SwarmState, n.Title, n.Body, n.SessionID)
			}
		})
	}
}

// The update that brings the notice must not announce what had already ended,
// not on its first start and not later, though the record is still followed.
func TestSwarmsThatEndedBeforeTheUpdateRaiseNoNotice(t *testing.T) {
	w := newWorld(t)
	w.beforeNotices = true
	w.restart()
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	other := w.session("shop", domain.KindOrchestrator, "other boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.goal(other, "second", domain.ConversationMessage{})
	w.run("second")
	w.work(builder, other, "build")
	w.settle("second", domain.TurnStateFailed)
	w.reader.goals[other] = failed("second", "boom", other, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.endGoal(boss, "goal")
	states := func() map[domain.SessionID]domain.SwarmState {
		out := map[domain.SessionID]domain.SwarmState{}
		for _, s := range w.swarms(domain.SwarmFilter{}) {
			out[s.SentToSessionID] = s.State
		}
		return out
	}
	if got := states(); got[boss] != domain.SwarmDone || got[other] != domain.SwarmFailed {
		t.Fatalf("before the update = %+v", got)
	}

	w.beforeNotices = false
	w.restart()
	w.clock = w.clock.Add(time.Hour)
	w.sweep()
	w.settle("build", domain.TurnStateCompleted)
	w.reader.workers[builder] = status("done", "build", builder)
	w.clock = w.clock.Add(time.Hour)
	w.sweep()
	w.restart()
	w.sweep()

	followed := w.swarms(domain.SwarmFilter{SessionID: other})
	if len(followed) != 1 || len(followed[0].Workers) != 1 || followed[0].Workers[0].State != domain.SwarmWorkerFinished {
		t.Fatalf("the ended record was not followed: %+v", followed)
	}
	if got := w.notices(); len(got) != 0 {
		t.Fatalf("notices for swarms that ended before the update = %+v", got)
	}
}

func TestARetriedSwarmThatEndsAgainRaisesAgain(t *testing.T) {
	w, boss := openSwarmFor(t, domain.ConversationMessage{})
	w.settle("goal", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "provider gave up", boss)
	w.sweep()

	w.retry(boss, "again", "goal")
	w.reopened()
	w.run("again")
	w.endGoal(boss, "again")

	got := w.notices()
	if len(got) != 2 || got[0].SwarmState != domain.SwarmFailed || got[1].SwarmState != domain.SwarmDone || got[0].SwarmID != got[1].SwarmID {
		t.Fatalf("notices = %+v", got)
	}
}

func TestAReadingThatIsNotSavedRaisesNoNotice(t *testing.T) {
	w, boss := openSwarmFor(t, domain.ConversationMessage{})
	w.settle("goal", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "boom", boss)
	w.reader.during = func() { w.retry(boss, "again", "goal") }
	w.sweep()

	w.reopened()
	if got := w.notices(); len(got) != 0 {
		t.Fatalf("notices = %+v", got)
	}
}
