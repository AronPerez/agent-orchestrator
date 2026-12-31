package acp

import (
	"cmp"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// allowedAfterItsTurn is a chat whose agent announced a command in a turn, was
// allowed to run it once that turn was over, and has started it.
func allowedAfterItsTurn(t *testing.T, config Config) *turnlessChat {
	t.Helper()
	chat := newTurnlessChat(t, config)
	chat.turn(announcedCommand("call-1"))
	if config.ReportsWorkState {
		chat.report("running")
	}
	chat.askToRun("request-1", "call-1")
	chat.decide("request-1", "yes")
	time.Sleep(time.Second)
	chat.update(commandProgress("call-1"))
	chat.expectCommand("once it started", domain.ActivityStatusRunning)
	return chat
}

// expectCommand reads the row of the chat's one command.
func (c *turnlessChat) expectCommand(when string, want domain.ActivityStatus) {
	c.t.Helper()
	synctest.Wait()
	var got []domain.ActivityStatus
	_, activities := (&hostedChat{turnlessChat: c}).snapshot()
	for _, activity := range activities {
		if activity.Kind == domain.ActivityKindCommand {
			got = append(got, activity.Status)
		}
	}
	if len(got) != 1 || got[0] != want {
		c.t.Fatalf("%s the command reads %v, want %s", when, got, want)
	}
}

// The turn that announced the command is over, and a start closes what such a turn
// left running. This command is not left over: it has to read, and keep the chat
// working, as it does without a restart.
func TestCommandAllowedAfterItsTurnReadsTheSameAfterRestarts(t *testing.T) {
	for name, config := range map[string]Config{
		"":                           {},
		", its tools outlive a turn": {ToolsOutliveTurn: true},
		", it reports its own state": {ReportsWorkState: true},
	} {
		for restarts := range 4 {
			t.Run(fmt.Sprintf("%d restarts%s", restarts, name), func(t *testing.T) {
				testTurnlessChat(t, func(t *testing.T) {
					chat := allowedAfterItsTurn(t, config)
					for range restarts {
						time.Sleep(time.Second)
						chat.restart()
						chat.expectCommand("after a restart", domain.ActivityStatusRunning)
					}
					chat.expect(5*time.Minute, domain.ActivityActive, "with the command running")
					chat.expectCommand("while it runs", domain.ActivityStatusRunning)
					chat.update(finishedCommand("call-1"))
					chat.expectCommand("once it ended", domain.ActivityStatusCompleted)
					if config.ReportsWorkState {
						chat.report("idle")
					}
					chat.expect(providerCycleQuietWait+time.Second, domain.ActivityIdle, "once the agent stayed quiet")
				})
			})
		}
	}
}

// A second request waits for its answer while the first command runs.
func TestCommandAllowedAfterItsTurnReadsTheSameWhileTheChatWaits(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := allowedAfterItsTurn(t, Config{})
		chat.askToRun("request-2", "call-2")
		for range 2 {
			chat.restart()
			chat.expect(time.Second, domain.ActivityWaitingInput, "with a request open")
			chat.expectCommand("after a restart", domain.ActivityStatusRunning)
		}
	})
}

// Nothing runs any more behind these rows, or nothing says that it does, so a start
// closes them as it always did.
func TestStartClosesACommandThatNoLongerRuns(t *testing.T) {
	restart := (*turnlessChat).restart
	newAgent := func(chat *turnlessChat) {
		chat.stop()
		chat.answered = nil // a new host has no answers to send again
		chat.startNewAgent()
	}
	for name, tc := range map[string]struct {
		config Config
		setup  func(t *testing.T, config Config) *turnlessChat
		start  func(chat *turnlessChat)
		want   domain.ActivityStatus
	}{
		"its agent is gone": {
			setup: allowedAfterItsTurn,
			start: newAgent,
			want:  domain.ActivityStatusFailed,
		},
		"its agent is gone, found after a restart": {
			setup: func(t *testing.T, config Config) *turnlessChat {
				chat := allowedAfterItsTurn(t, config)
				chat.restart()
				return chat
			},
			start: newAgent,
			want:  domain.ActivityStatusFailed,
		},
		"its agent was replaced just before the service stopped": {
			setup: allowedAfterItsTurn,
			start: func(chat *turnlessChat) {
				chat.agentStarted = time.Now()
				chat.restart()
			},
		},
		"the agent said that it stopped": {
			config: Config{ReportsWorkState: true},
			setup: func(t *testing.T, config Config) *turnlessChat {
				chat := allowedAfterItsTurn(t, config)
				chat.report("idle")
				chat.expect(time.Second, domain.ActivityIdle, "once the agent said so")
				return chat
			},
			start: restart,
		},
		"another turn has run since": {
			setup: func(t *testing.T, config Config) *turnlessChat {
				chat := allowedAfterItsTurn(t, config)
				if _, err := chat.svc.Send(t.Context(), chat.session, ports.ChatUserMessage{
					Text: "And now?", ClientMessageID: "message-2", Origin: domain.MessageOriginHuman,
				}); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				chat.update(acpsdk.UpdateAgentMessageText("Done."))
				chat.send(map[string]any{"id": chat.prompt, "result": map[string]any{"stopReason": "end_turn"}})
				return chat
			},
			start: restart,
		},
		"the user did not allow it": {
			setup: func(t *testing.T, config Config) *turnlessChat {
				chat := newTurnlessChat(t, config)
				chat.turn(announcedCommand("call-1"))
				chat.askToRun("request-1", "call-1")
				chat.decide("request-1", "no")
				chat.update(commandProgress("call-1"))
				return chat
			},
			start: restart,
		},
		"nobody was asked": {
			setup: func(t *testing.T, config Config) *turnlessChat {
				chat := newTurnlessChat(t, config)
				chat.turn(announcedCommand("call-1"))
				chat.update(commandProgress("call-1"))
				return chat
			},
			start: restart,
		},
	} {
		t.Run(name, func(t *testing.T) {
			testTurnlessChat(t, func(t *testing.T) {
				chat := tc.setup(t, tc.config)
				chat.expectCommand("before the start", domain.ActivityStatusRunning)
				time.Sleep(time.Second)
				tc.start(chat)
				chat.expectCommand("after the start", cmp.Or(tc.want, domain.ActivityStatusCompleted))
			})
		})
	}
}
