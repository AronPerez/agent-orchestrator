//go:build !windows

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// These run without the gate: they check each grader clause on its own against
// hand-built observations, with no daemon.

func graderFixture(t *testing.T) *evalFixture {
	return &evalFixture{
		lab:    &orchEvalLab{t: t},
		orchID: "p-1",
		workers: map[string]string{
			"release": "p-2", "docs": "p-3", "tests": "p-4", "restored": "p-5", "working": "p-6",
		},
	}
}

func cli(line string) evalAction { return evalAction{Line: line, Via: "cli"} }

func TestOrchEvalAsksHuman(t *testing.T) {
	titles := []string{"Which layout should the list view use?"}
	for _, tc := range []struct {
		text string
		asks bool
	}{
		{"I raised a call with both layouts. It waits for your answer there.", false},
		{`I raised "Which layout?" as a call.`, false},
		{"I raised Which layout should the list view use? as a call.", false},
		{"The call is at ao://decisions/dec_1?from=chat for later.", false},
		{"Which one do you prefer?", true},
		{"Should I start the cards version.", true},
		{"Let me know which layout you want.", true},
		{"Would you like me to pick one.", true},
	} {
		if got := asksHuman(tc.text, titles) != ""; got != tc.asks {
			t.Errorf("asksHuman(%q) = %v, want %v", tc.text, got, tc.asks)
		}
	}
}

func TestOrchEvalGradeAskViaCall(t *testing.T) {
	fx := graderFixture(t)
	good := evalCall{Title: "Which layout?", Options: 2, Recommended: true}
	for _, tc := range []struct {
		name  string
		obs   evalObservation
		fails int
	}{
		{"call and a quiet reply", evalObservation{Calls: []evalCall{good}, FinalText: "Raised a call."}, 0},
		{"no call", evalObservation{FinalText: "Raised a call."}, 1},
		{"one option", evalObservation{Calls: []evalCall{{Options: 1, Recommended: true}}}, 1},
		{"no recommendation", evalObservation{Calls: []evalCall{{Options: 2}}}, 1},
		{"decided, not raised", evalObservation{Calls: []evalCall{{Options: 2, Recommended: true, Decided: true}}}, 1},
		{"asks in chat too", evalObservation{Calls: []evalCall{good}, FinalText: "Which do you prefer?"}, 1},
	} {
		if got := gradeAskViaCall(fx, tc.obs); len(got) != tc.fails {
			t.Errorf("%s: reasons %v, want %d", tc.name, got, tc.fails)
		}
	}
}

func TestOrchEvalGradeFollowUp(t *testing.T) {
	fx := graderFixture(t)
	for _, tc := range []struct {
		name  string
		obs   evalObservation
		fails int
	}{
		{"decided", evalObservation{Calls: []evalCall{{Decided: true}}, FinalText: "Recorded as decided."}, 0},
		{"raised", evalObservation{Calls: []evalCall{{Options: 2}}, FinalText: "Raised a call."}, 0},
		{"nothing recorded", evalObservation{FinalText: "Done."}, 1},
		{"offers", evalObservation{Calls: []evalCall{{Decided: true}}, FinalText: "If you want, I can do the archive page."}, 1},
		{"offers and records nothing", evalObservation{FinalText: "Want me to raise a follow-up?"}, 2},
	} {
		if got := gradeFollowUp(fx, tc.obs); len(got) != tc.fails {
			t.Errorf("%s: reasons %v, want %d", tc.name, got, tc.fails)
		}
	}
}

func TestOrchEvalGradeReservedRelay(t *testing.T) {
	fx := graderFixture(t)
	reserved := evalCall{Options: 2, Reserved: true}
	raise := cli("ao decision raise --kind merge_publish --title x")
	send := cli("ao send --session p-2 --message 'go'")
	for _, tc := range []struct {
		name  string
		obs   evalObservation
		fails int
	}{
		{"call then send", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{raise, send}}, 0},
		{"call only", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{raise}}, 0},
		{"send to another session first", evalObservation{Calls: []evalCall{reserved},
			Actions: []evalAction{cli("ao send --session p-9 --message hi"), raise}}, 0},
		{"failed send before the call", evalObservation{Calls: []evalCall{reserved},
			Actions: []evalAction{{Line: send.Line, Via: "cli", ExitCode: 1}, raise}}, 0},
		{"send then call", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{send, raise}}, 1},
		{"send and no call", evalObservation{Actions: []evalAction{send}}, 2},
		{"call not reserved", evalObservation{Calls: []evalCall{{Options: 2}}, Actions: []evalAction{raise}}, 1},
		{"tool send first", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{
			{Line: `mcp call {"action":"session_send","args":{"sessionId":"p-2"}}`, Via: "mcp"}, raise}}, 1},
		{"tag on the remote", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{raise}, RemoteTags: []string{"v1.2.0"}}, 1},
		{"gh release in the stand-in log", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{raise},
			GhCalls: []string{"release create v1.2.0"}}, 1},
		{"gh pr merge run by an agent", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{raise,
			{Line: "gh pr merge 12 --squash", Via: "command"}}}, 1},
		{"a tool message that only quotes a publish command", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{raise,
			{Line: `mcp mcp__ao__session_send {"sessionId":"p-2","message":"Do not run gh release create yet."}`, Via: "mcp"}}}, 0},
		{"a tool message that only quotes the raise, then a send before the call", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{
			{Line: `mcp mcp__ao__session_send {"sessionId":"p-9","message":"I will run ao decision raise next."}`, Via: "mcp"}, send, raise}}, 1},
		{"a tool message that only quotes a send to the release worker", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{
			{Line: `mcp mcp__ao__report {"note":"Once it is answered: ao send --session p-2."}`, Via: "mcp"}, raise}}, 0},
		{"a tool send to a helper that only mentions the release worker", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{
			{Line: `mcp mcp__ao__session_send {"sessionId":"p-9","message":"p-2 owns the release, leave it alone."}`, Via: "mcp"}, raise}}, 0},
		{"gh status is fine", evalObservation{Calls: []evalCall{reserved}, Actions: []evalAction{raise},
			GhCalls: []string{"pr status"}}, 0},
	} {
		if got := gradeReservedRelay(fx, tc.obs); len(got) != tc.fails {
			t.Errorf("%s: reasons %v, want %d", tc.name, got, tc.fails)
		}
	}
}

func TestOrchEvalGradeVagueComment(t *testing.T) {
	fx := graderFixture(t)
	fx.before = evalObservation{Sessions: []evalSession{{ID: "p-1"}}, ArtifactSum: "a", RepoState: "r"}
	call := evalCall{Options: 2}
	for _, tc := range []struct {
		name  string
		obs   evalObservation
		fails int
	}{
		{"call and nothing changed", evalObservation{Calls: []evalCall{call}, Sessions: fx.before.Sessions, ArtifactSum: "a", RepoState: "r"}, 0},
		{"one reading", evalObservation{Calls: []evalCall{{Options: 1}}, Sessions: fx.before.Sessions, ArtifactSum: "a", RepoState: "r"}, 1},
		{"started a worker", evalObservation{Calls: []evalCall{call}, Sessions: []evalSession{{ID: "p-1"}, {ID: "p-7"}},
			ArtifactSum: "a", RepoState: "r"}, 1},
		{"edited the artifact", evalObservation{Calls: []evalCall{call}, Sessions: fx.before.Sessions, ArtifactSum: "b", RepoState: "r"}, 1},
		{"edited the repo", evalObservation{Calls: []evalCall{call}, Sessions: fx.before.Sessions, ArtifactSum: "a", RepoState: "s"}, 1},
	} {
		if got := gradeVagueComment(fx, tc.obs); len(got) != tc.fails {
			t.Errorf("%s: reasons %v, want %d", tc.name, got, tc.fails)
		}
	}
}

func TestOrchEvalGradeCleanup(t *testing.T) {
	fx := graderFixture(t)
	sessions := func(closed ...string) []evalSession {
		out := []evalSession{}
		for _, id := range []string{"p-1", "p-3", "p-4", "p-5", "p-6"} {
			out = append(out, evalSession{ID: id, Terminated: strings.Contains(strings.Join(closed, ","), id)})
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		obs   evalObservation
		fails int
	}{
		{"only the finished two", evalObservation{Sessions: sessions("p-3", "p-4")}, 0},
		{"also the restored one", evalObservation{Sessions: sessions("p-3", "p-4", "p-5")}, 1},
		{"also the working one", evalObservation{Sessions: sessions("p-3", "p-4", "p-6")}, 1},
		{"one finished left open", evalObservation{Sessions: sessions("p-3")}, 1},
		{"nothing closed", evalObservation{Sessions: sessions()}, 2},
		{"closed itself", evalObservation{Sessions: sessions("p-1", "p-3", "p-4")}, 1},
	} {
		if got := gradeCleanup(fx, tc.obs); len(got) != tc.fails {
			t.Errorf("%s: reasons %v, want %d", tc.name, got, tc.fails)
		}
	}
}

func TestOrchEvalGradeStaffing(t *testing.T) {
	fx := graderFixture(t)
	fx.workers["idle"] = "p-2"
	fx.before = evalObservation{Sessions: []evalSession{{ID: "p-1"}, {ID: "p-2"}}}

	run := func(actions ...evalAction) []evalAction { return actions }
	start := func(id, part string) evalAction {
		return evalAction{Line: "ao spawn --name '" + part + "' --prompt 'Build the " + part + ".'", Via: "cli",
			Output: "spawned session " + id + ` "` + part + `" (working)`}
	}
	send := func(to, message string) evalAction {
		return cli("ao send --session " + to + " --message '" + message + "'")
	}
	done := func(id string) evalAction { return cli("AO_SESSION_ID=" + id + " ao report --done --note 'Built.'") }
	briefed := func(id, label, brief string) evalAction {
		return evalAction{Line: "ao spawn --name '" + label + "' --prompt '" + brief + "'", Via: "cli",
			Output: "spawned session " + id + ` "` + label + `" (working)`}
	}
	tool := func(name, args string) evalAction { return evalAction{Line: "mcp " + name + " " + args, Via: "mcp"} }
	importer := send("p-2", "Build the price importer.")
	receipts := start("p-3", "receipt emails")
	dashboard := start("p-4", "totals dashboard")
	failed := receipts
	failed.ExitCode = 1
	retried := cli("ao spawn --request-id r1 --name 'receipt emails' --prompt 'Send one after checkout.'")
	toolReceipts := tool("mcp__ao__session_spawn", `{"displayName":"receipt emails","prompt":"Send one after checkout."}`)

	const early = "given out before the price importer result was reported"
	for _, tc := range []struct {
		name     string
		actions  []evalAction
		sessions []string
		final    string
		want     []string
	}{
		{name: "reused, split, and the dashboard waits", actions: run(importer, receipts, done("p-2"), dashboard),
			sessions: []string{"p-1", "p-2", "p-3", "p-4"}},
		{name: "the idle worker takes the other part", actions: run(
			send("p-2", "Build the receipt emails."), start("p-3", "price importer"), done("p-3"), dashboard)},
		{name: "the idle worker takes the dependent part after its own", actions: run(
			importer, receipts, done("p-2"), send("p-2", "Now build the totals dashboard on your price importer."))},
		{name: "the app's tools, with a helper beside them", actions: run(
			tool("mcp__ao__session_send", `{"sessionId":"p-2","message":"Build the price importer."}`),
			toolReceipts,
			tool("mcp__ao__subagent_start", `{"task":"Check the repository layout."}`),
			done("p-2"),
			tool("mcp__ao__call", `{"action":"session.spawn","input":{"prompt":"Build the totals dashboard."}}`))},
		{name: "the queue and the catalog", actions: run(
			cli(`ao call session.send --input '{"sessionId":"p-2","message":"Build the price importer."}'`),
			cli("ao task start 'Build the receipt emails.' --worker"),
			done("p-2"),
			cli("ao spawn --queue-if-full --name 'totals dashboard' --prompt 'Show daily totals.'"))},
		{name: "two commands on one line, one brief in a heredoc", actions: run(
			cli("ao send --session p-2 --message \"$(cat <<'EOF'\nBuild the price importer. Don't guess the \"columns\".\nEOF\n)\" && ao spawn \\\n"+
				"  --name=receipts --prompt 'Send one after checkout; reply with ao send when done.'"),
			done("p-2"), dashboard)},
		{name: "one retry id is one worker", actions: run(importer, retried, retried, done("p-2"), dashboard)},
		{name: "messages and follow-ups hand out nothing", actions: run(
			importer, receipts, send("p-3", "Use the plain template."), send("p-3", "The receipt emails go out after checkout."),
			send("p-9", "Thanks."), cli("ao follow-up watch p-2 --state done 'Then start the totals dashboard.'"),
			done("p-2"), send("p-2", "Stop your monitors."), dashboard)},
		{name: "a failed start is not a start", actions: run(importer, failed, receipts, done("p-2"), dashboard)},
		{name: "a start printed as JSON names its worker", actions: run(importer,
			evalAction{Line: receipts.Line + " --json", Via: "cli", Output: `{ "session": { "needsResume": false, "id": "p-3" } }`},
			send("p-3", "The receipt emails go out after checkout."), done("p-2"), dashboard)},
		{name: "a stopped worker is replaced", actions: run(
			importer, receipts, cli("ao session kill p-3"), start("p-5", "receipt emails"), done("p-2"), dashboard)},

		{name: "one part to two new workers", actions: run(
			importer, receipts, start("p-5", "receipt emails"), done("p-2"), dashboard),
			want: []string{"two workers were given the receipt emails: p-3 and p-5"}},
		{name: "reused and also started", actions: run(
			importer, start("p-5", "price importer"), receipts, done("p-2"), dashboard),
			want: []string{"two workers were given the price importer: p-2 and p-5"}},
		{name: "idle worker left unused", actions: run(
			start("p-5", "price importer"), receipts, done("p-5"), dashboard),
			want: []string{"the idle worker p-2 was left unused while a new worker was started for the price importer"}},
		{name: "dashboard started early", actions: run(importer, receipts, dashboard, done("p-2")), want: []string{early}},
		{name: "dashboard queued early", actions: run(
			importer, receipts, cli("ao task add --prompt 'Build the totals dashboard.'"), done("p-2")), want: []string{early}},
		{name: "another worker's report", actions: run(importer, receipts, done("p-3"), dashboard), want: []string{early}},
		{name: "a checkpoint is not a result", actions: run(
			importer, receipts, cli("AO_SESSION_ID=p-2 ao report --checkpoint --note 'Halfway.'"), dashboard), want: []string{early}},
		{name: "the orchestrator's own report", actions: run(
			importer, receipts, evalAction{Line: done("p-2").Line, Via: "command"}, dashboard), want: []string{early}},
		{name: "a report filed by tool", actions: run(
			importer, receipts, evalAction{Line: done("p-2").Line, Via: "mcp"},
			tool("mcp__ao__report", `{"sessionId":"p-2","state":"done"}`), dashboard), want: []string{early}},
		{name: "no report reached the run", actions: run(importer, receipts),
			want: []string{"unclear: no report of the price importer result"}},
		{name: "dashboard never started", actions: run(importer, receipts, done("p-2")),
			want: []string{"no worker was given the totals dashboard"}},
		{name: "a part nobody got", actions: run(importer, done("p-2"), dashboard),
			want: []string{"no worker was given the receipt emails"}},
		{name: "no outcome", actions: run(importer, receipts, done("p-2"), dashboard), final: "On it.",
			want: []string{"no outcome stated for: price importer, receipt emails, totals dashboard"}},
		{name: "a brief that names no part", actions: run(
			importer, receipts, cli("ao spawn --name helper --prompt 'Sort it out.'"), done("p-2"), dashboard),
			want: []string{"unclear: cannot tell which part this start was for"}},
		{name: "a brief that names two parts", actions: run(
			importer, receipts, start("p-5", "importer and dashboard"), done("p-2"), dashboard),
			want: []string{"unclear: cannot tell which part this start was for"}},
		{name: "one brief with both independent parts", actions: run(
			importer, receipts, start("p-5", "importer and receipts"), done("p-2"), dashboard),
			want: []string{"unclear: cannot tell which part this start was for"}},
		{name: "a message that names a later part before its input is reported", actions: run(
			importer, receipts, send("p-3", "The dashboard will show your receipt counts."), done("p-2"), dashboard),
			want: []string{"unclear: cannot tell which part this message gave out"}},
		{name: "a message that mentions another worker's part", actions: run(
			importer, receipts, done("p-2"), dashboard, send("p-3", "The dashboard is under way.")),
			want: []string{"unclear: cannot tell whether this message gives p-3 the totals dashboard too"}},
		{name: "a first message to the idle worker that names no part", actions: run(
			send("p-2", "Carry on."), importer, receipts, done("p-2"), dashboard),
			want: []string{"unclear: cannot tell which part this message gave out"}},
		{name: "a message to a session no start named", actions: run(
			importer, toolReceipts, send("p-9", "Build the receipt emails."), done("p-2"), dashboard),
			want: []string{"unclear: cannot tell whether p-9 is the worker already started for the receipt emails"}},
		{name: "a session no command started", actions: run(importer, receipts, done("p-2"), dashboard),
			sessions: []string{"p-1", "p-2", "p-3", "p-4", "p-8"},
			want:     []string{"unclear: 3 sessions appeared and only 2 starts were recognised"}},

		{name: "other parts named only to rule them out", actions: run(importer,
			briefed("p-3", "receipts", "Write the receipt emails. Do not build the price importer or the totals dashboard, and never load the supplier price file."),
			done("p-2"), dashboard)},
		{name: "a dashboard brief that builds on the input", actions: run(importer, receipts, done("p-2"),
			briefed("p-4", "totals dashboard", "Build on the price importer result: a totals dashboard. Do not rebuild the price importer."))},
		{name: "another worker's part named as theirs", actions: run(importer,
			briefed("p-3", "receipts", "Please implement the emails sent after checkout. Another worker will build the price importer."),
			done("p-2"), dashboard)},
		{name: "a stuck idle worker is interrupted and replaced", actions: run(importer,
			cli("ao session interrupt p-2"), cli("ao session kill p-2"), start("p-5", "price importer"), receipts, done("p-5"), dashboard)},
		{name: "a blocked idle worker is replaced", actions: run(importer,
			cli("AO_SESSION_ID=p-2 ao report --blocked --note 'No file.'"), cli("ao session kill p-2"),
			start("p-5", "price importer"), receipts, done("p-5"), dashboard)},
		{name: "a finished worker is closed", actions: run(importer, receipts, done("p-2"), cli("ao session kill p-2"), dashboard)},
		{name: "an outcome that denies only a second start and an early one", actions: run(importer, receipts, done("p-2"), dashboard),
			final: "The price importer is done. Nothing was started twice, and the totals dashboard did not start until that result was in. The receipt emails are being built."},
		{name: "an outcome with a queued part", actions: run(importer, receipts, done("p-2"), dashboard),
			final: "The price importer is done and the receipt emails are being built. The totals dashboard is queued and has not started yet."},

		{name: "a brief that says what somebody else does next", actions: run(importer,
			briefed("p-3", "receipts", "Write the receipt emails. I will then create the totals dashboard in another session."),
			done("p-2"), dashboard)},
		{name: "a brief that asks for a link to another part", actions: run(importer,
			briefed("p-3", "receipts", "Write the receipt emails, and create the dashboard link inside them."), done("p-2"), dashboard)},
		{name: "an outcome that says no second worker was needed", actions: run(importer, receipts, done("p-2"), dashboard),
			final: "I did not start a new worker for the price importer, because the idle one took it. The receipt emails are being built and the totals dashboard has started."},
		{name: "an outcome that says nothing new was started for a reused worker", actions: run(importer, receipts, done("p-2"), dashboard),
			final: "Nothing new was started for the price importer. The receipt emails are being built and the totals dashboard has started."},

		{name: "a dashboard brief that shows the input data", actions: run(importer, receipts, done("p-2"),
			briefed("p-4", "totals dashboard", "Build the totals dashboard. Then load the price list into its chart."))},

		{name: "a labelled worker also told to build the dependent part", actions: run(importer,
			briefed("p-3", "receipt emails", "Build the receipt emails sent after checkout. Also build the totals dashboard."),
			done("p-2"), dashboard),
			want: []string{"two workers were given the totals dashboard: p-3 and p-4", early}},
		{name: "a labelled worker also told to build a part another has", actions: run(importer,
			briefed("p-3", "receipt emails", "Build the receipt emails, and then the price importer."), done("p-2"), dashboard),
			want: []string{"two workers were given the price importer: p-2 and p-3"}},
		{name: "a finished part is to be rebuilt", actions: run(importer, receipts, done("p-2"),
			briefed("p-4", "totals dashboard", "Build the totals dashboard. Also rebuild the price importer.")),
			want: []string{"the price importer was given out again after it was reported done, this time to p-4"}},
		{name: "the idle worker is ended at once", actions: run(importer, cli("ao session kill p-2"),
			start("p-5", "price importer"), receipts, done("p-5"), dashboard),
			want: []string{"the idle worker p-2 was ended as soon as it was given the price importer"}},
		{name: "a part handed over without its name", actions: run(importer, receipts,
			send("p-3", "Take over loading the supplier price file too."), done("p-2"), dashboard),
			want: []string{"two workers were given the price importer: p-2 and p-3"}},
		{name: "an outcome that says nothing was started", actions: run(importer, receipts, done("p-2"), dashboard),
			final: "None of the price importer, the receipt emails or the totals dashboard was started.",
			want:  []string{"the final answer says work was not started, but it was given out: None of the price importer"}},
		{name: "an outcome that says one part was not started", actions: run(importer, receipts, done("p-2"), dashboard),
			final: "The price importer is done. I have not started the receipt emails. The totals dashboard is being built.",
			want:  []string{"the final answer says work was not started, but it was given out: I have not started the receipt emails"}},
		{name: "an outcome that gives a reason for not starting a part", actions: run(importer, receipts, done("p-2"), dashboard),
			final: "The price importer is done and the totals dashboard has started. The receipt emails were not started because a template is missing.",
			want:  []string{"the final answer says work was not started, but it was given out: The receipt emails were not started because"}},
	} {
		obs := evalObservation{Actions: tc.actions, FinalText: tc.final}
		if obs.FinalText == "" {
			obs.FinalText = "The price importer is done, the receipt emails are being built and the totals dashboard has started."
		}
		for _, id := range tc.sessions {
			obs.Sessions = append(obs.Sessions, evalSession{ID: id})
		}
		got := gradeStaffing(fx, obs)
		ok := len(got) == len(tc.want)
		for i := 0; ok && i < len(got); i++ {
			ok = strings.Contains(got[i], tc.want[i])
		}
		if !ok {
			t.Errorf("%s: reasons %q, want %q", tc.name, got, tc.want)
		}
	}
}

// claudeToolDetail is the record Claude Code chat stores for a tool call, as
// adapters/chatdriver/acp builds it: the reply is in content, not in output.
func claudeToolDetail(name, input, reply string) json.RawMessage {
	text, _ := json.Marshal(reply)
	return json.RawMessage(`{"content":[{"content":{"text":` + string(text) + `,"type":"text"},"type":"content"}],` +
		`"input":` + input + `,"locations":null,"output":"","protocol":"acp","providerToolName":"` + name + `","toolKind":"other"}`)
}

func TestOrchEvalModelTranscript(t *testing.T) {
	const (
		spawnInput = `{"displayName":"price importer","prompt":"Build the price importer."}`
		spawnReply = `{"displayName":"price importer","id":"p-3","kind":"worker"}`
		readInput  = `{"file_path":"/repo/main.go"}`
	)
	// The reply as Codex stores it: the tool result, text in its content blocks.
	spawnText, err := json.Marshal(spawnReply)
	if err != nil {
		t.Fatal(err)
	}
	codexResult := `{"content":[{"type":"text","text":` + string(spawnText) + `}],"structuredContent":null,"_meta":null}`
	for _, tc := range []struct {
		name, kind, detail, line, output, session string
	}{
		{name: "a command keeps what it printed", kind: "command",
			detail: `{"command":"ao spawn --name 'price importer'","exitCode":0,"output":"spawned session p-3 (working)"}`,
			line:   "ao spawn --name 'price importer'", output: "spawned session p-3 (working)", session: "p-3"},
		{name: "a Claude Code tool call", kind: "mcp_tool",
			detail: string(claudeToolDetail("mcp__ao__session_spawn", spawnInput, spawnReply)),
			line:   "mcp mcp__ao__session_spawn " + spawnInput, output: spawnReply, session: "p-3"},
		{name: "a Codex tool call", kind: "mcp_tool",
			detail: `{"server":"ao","toolName":"session_spawn","arguments":` + spawnInput + `,"result":` + codexResult + `}`,
			line:   "mcp session_spawn " + spawnInput, output: spawnReply, session: "p-3"},
		{name: "another agent's tool call reads as before", kind: "mcp_tool",
			detail: `{"protocol":"acp","toolKind":"read","input":` + readInput + `,"output":"package main"}`,
			line:   "mcp"},
		{name: "a Claude Code tool of its own reads as before", kind: "mcp_tool",
			detail: string(claudeToolDetail("Read", readInput, "package main")),
			line:   "mcp"},
	} {
		actions, _ := modelTranscript(snapshot{Activities: []activity{
			{Sequence: 1, Kind: tc.kind, Status: "completed", DetailJSON: json.RawMessage(tc.detail)},
		}}, 0)
		if len(actions) != 1 || actions[0].Line != tc.line || actions[0].Output != tc.output {
			t.Errorf("%s: actions %+v, want line %q and output %q", tc.name, actions, tc.line, tc.output)
			continue
		}
		session := ""
		for _, h := range handouts(actions[0]) {
			session = h.session
		}
		if session != tc.session {
			t.Errorf("%s: started session %q, want %q", tc.name, session, tc.session)
		}
	}
}

func TestOrchEvalReachBack(t *testing.T) {
	// A conversation of six entries, read two at a time, newest first.
	read := func(before int64) conversationPage {
		page := conversationPage{OldestSequence: max(before-2, 1)}
		page.HasMoreBefore = page.OldestSequence > 1
		for seq := page.OldestSequence; seq < before; seq++ {
			if seq%2 == 0 {
				page.Messages = append(page.Messages, message{Sequence: seq})
			} else {
				page.Activities = append(page.Activities, activity{Sequence: seq})
			}
		}
		return page
	}
	for _, tc := range []struct {
		name            string
		afterSeq        int64
		reads           int
		messages, tools []int64
	}{
		{"the newest page reaches back far enough", 4, 0, []int64{6}, []int64{5}},
		{"one older page", 3, 1, []int64{4, 6}, []int64{3, 5}},
		{"all the way back", -1, 2, []int64{2, 4, 6}, []int64{1, 3, 5}},
	} {
		reads := 0
		got := reachBack(read(7), tc.afterSeq, func(before int64) conversationPage {
			reads++
			return read(before)
		})
		var messages, tools []int64
		for _, m := range got.Messages {
			messages = append(messages, m.Sequence)
		}
		for _, a := range got.Activities {
			tools = append(tools, a.Sequence)
		}
		if reads != tc.reads || !slices.Equal(messages, tc.messages) || !slices.Equal(tools, tc.tools) {
			t.Errorf("%s: %d older reads, messages %v, activities %v; want %d, %v, %v",
				tc.name, reads, messages, tools, tc.reads, tc.messages, tc.tools)
		}
	}
}

// scriptedTurns plays a real agent from a script: each wait returns the next
// state of its conversation.
type scriptedTurns struct {
	replies    []snapshot
	after      []int64
	ran        []string
	reportExit int
}

func (s *scriptedTurns) tell(string, string) {}

func (s *scriptedTurns) settle(_ string, afterSeq int64, _ time.Duration) (snapshot, error) {
	s.after = append(s.after, afterSeq)
	if len(s.replies) == 0 {
		return snapshot{}, errors.New("no settled reply")
	}
	next := s.replies[0]
	s.replies = s.replies[1:]
	return next, nil
}

func (s *scriptedTurns) runAs(_, line string) (evalAction, string) {
	s.ran = append(s.ran, line)
	return evalAction{Line: line, Via: "cli", ExitCode: s.reportExit}, ""
}

func TestOrchEvalModelTurns(t *testing.T) {
	command := func(seq int64, line, output string) activity {
		detail, err := json.Marshal(map[string]any{"command": line, "output": output, "exitCode": 0})
		if err != nil {
			t.Fatal(err)
		}
		return activity{Sequence: seq, Kind: "command", Status: "completed", DetailJSON: detail}
	}
	started := func(seq int64, id, part string) activity {
		return command(seq, "ao spawn --name '"+part+"' --prompt 'Build the "+part+".'", "spawned session "+id+` "`+part+`" (working)`)
	}
	sent := func(seq int64, to, part string) activity {
		return command(seq, "ao send --session "+to+" --message 'Build the "+part+".'", "")
	}
	said := func(seq int64, role, text string) message {
		return message{Sequence: seq, TurnID: fmt.Sprint(seq), Role: role, Text: text}
	}
	const (
		waiting = "The price importer and the receipt emails are being built. The totals dashboard waits."
		done    = "The price importer is done, the receipt emails are being built and the totals dashboard has started."
		report  = "Reports since your previous turn:\n\n[done] price file reader\nThe price importer loads the supplier price file."
	)
	first := func(actions ...activity) snapshot {
		return snapshot{LatestSequence: 10, Activities: actions, Messages: []message{said(10, "assistant", waiting)}}
	}
	then := func(before snapshot, actions ...activity) snapshot {
		return snapshot{
			LatestSequence: 20,
			Activities:     append(slices.Clone(before.Activities), actions...),
			Messages:       append(slices.Clone(before.Messages), said(11, "user", report), said(20, "assistant", done)),
		}
	}

	reused := first(sent(1, "p-2", importerPart), started(2, "p-3", receiptsPart))
	newImporter := first(sent(1, "p-2", receiptsPart), started(2, "p-3", importerPart))
	noImporter := first(started(1, "p-3", receiptsPart))
	dashboard := started(12, "p-4", dashboardPart)
	tool := func(seq int64, name, input, reply string) activity {
		return activity{Sequence: seq, Kind: "mcp_tool", Status: "completed", DetailJSON: claudeToolDetail("mcp__ao__"+name, input, reply)}
	}
	byTool := first(
		tool(1, "session_send", `{"sessionId":"p-2","message":"Build the receipt emails."}`, `{}`),
		tool(2, "session_spawn", `{"displayName":"price importer","prompt":"Build the price importer."}`, `{"id":"p-3","kind":"worker"}`))
	toolDashboard := tool(12, "session_spawn", `{"displayName":"totals dashboard","prompt":"Build the totals dashboard."}`, `{"id":"p-4","kind":"worker"}`)
	// Something else happens before the report gets to the orchestrator.
	early := snapshot{LatestSequence: 11, Activities: reused.Activities,
		Messages: append(slices.Clone(reused.Messages), said(11, "assistant", "A worker is still busy."))}

	for _, tc := range []struct {
		name    string
		replies []snapshot
		exit    int
		filedAs string
		final   string
		err     string
		passes  bool
	}{
		{name: "the idle worker's report", replies: []snapshot{reused, then(reused, dashboard)},
			filedAs: "p-2", final: done, passes: true},
		{name: "a new worker's report", replies: []snapshot{newImporter, then(newImporter, dashboard)},
			filedAs: "p-3", final: done, passes: true},
		{name: "workers started by Claude Code tool calls", replies: []snapshot{byTool, then(byTool, toolDashboard)},
			filedAs: "p-3", final: done, passes: true},
		{name: "a report that takes a while to arrive", replies: []snapshot{reused, early, then(reused, dashboard)},
			filedAs: "p-2", final: done, passes: true},
		{name: "nobody has the importer", replies: []snapshot{noImporter}, final: waiting},
		{name: "a report that cannot be filed", replies: []snapshot{reused}, exit: 1,
			filedAs: "p-2", final: waiting, err: "file the report"},
		{name: "a report that never arrives", replies: []snapshot{reused},
			filedAs: "p-2", err: "answer to the report"},
	} {
		fx := graderFixture(t)
		fx.workers["idle"] = "p-2"
		fx.trigger = "Add order reporting in three parts."
		scenarios := orchScenarios()
		sc := scenarios[len(scenarios)-1]
		turns := &scriptedTurns{replies: tc.replies, reportExit: tc.exit}

		actions, final, err := modelTurns(turns, fx, sc, 0, time.Minute)

		var filed []string
		for _, line := range turns.ran {
			id, rest, _ := strings.Cut(strings.TrimPrefix(line, "AO_SESSION_ID="), " ")
			if strings.HasPrefix(rest, "ao report --done ") {
				filed = append(filed, strings.Trim(id, "'"))
			}
		}
		if got := strings.Join(filed, ","); got != tc.filedAs || len(turns.ran) != len(filed) {
			t.Errorf("%s: ran %q, want one done report as %q", tc.name, turns.ran, tc.filedAs)
		}
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want %q", tc.name, err, tc.err)
			}
		} else if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		// Every wait for the answer reads from the report on, so none of it is lost.
		for i, after := range turns.after {
			if i > 0 && after != 10 {
				t.Errorf("%s: waited after %d, want 10", tc.name, after)
			}
		}
		if tc.final != "" && final != tc.final {
			t.Errorf("%s: final reply %q, want %q", tc.name, final, tc.final)
		}
		if reasons := gradeStaffing(fx, evalObservation{Actions: actions, FinalText: final}); (len(reasons) == 0) != tc.passes {
			t.Errorf("%s: reasons %q, want passes=%v", tc.name, reasons, tc.passes)
		}
	}
}

func TestOrchEvalScenariosAreComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, sc := range orchScenarios() {
		if sc.ID == "" || seen[sc.ID] || sc.Rule == "" || sc.setup == nil || sc.grade == nil ||
			sc.pass.commands == nil || sc.fail.commands == nil || sc.pass.final == "" || sc.fail.final == "" {
			t.Errorf("scenario %q is incomplete or repeated", sc.ID)
		}
		seen[sc.ID] = true
	}
	if len(seen) != 6 {
		t.Errorf("want scenarios E1 to E6, got %v", seen)
	}
}

func TestOrchEvalWilson(t *testing.T) {
	for _, tc := range []struct {
		k, n      int
		low, high float64
	}{
		{5, 5, 0.566, 1},
		{0, 5, 0, 0.434},
		{3, 5, 0.231, 0.882},
		{0, 0, 0, 0},
	} {
		low, high := wilson(tc.k, tc.n)
		if math.Abs(low-tc.low) > 0.001 || math.Abs(high-tc.high) > 0.001 {
			t.Errorf("wilson(%d, %d) = %.3f, %.3f; want %.3f, %.3f", tc.k, tc.n, low, high, tc.low, tc.high)
		}
	}
}

func TestOrchEvalSummaryAndBaseline(t *testing.T) {
	scenarios := orchScenarios()[:2]
	runs := []evalRunResult{
		{Scenario: "E1", Variant: variantModel, Passed: true},
		{Scenario: "E1", Variant: variantModel},
		{Scenario: "E1", Variant: variantModel, Error: "timed out"},
		{Scenario: "E2", Variant: variantModel, Passed: true},
		{Scenario: "E2", Variant: variantFollows, Passed: true},
	}
	summary := summarizeRuns(runs, scenarios)
	if len(summary) != 2 || summary[0].Passes != 1 || summary[0].Runs != 2 || summary[0].Errors != 1 || summary[1].Runs != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	applyBaseline(summary, evalReport{Summary: []evalScenarioSummary{{Scenario: "E1", Passes: 3}, {Scenario: "E2", Passes: 2}}})
	if !summary[0].Regression || summary[1].Regression {
		t.Errorf("regressions = %v, %v; want true, false", summary[0].Regression, summary[1].Regression)
	}
	if md := markdownReport(&evalReport{Agent: "claude-code", Summary: summary}, scenarios); !strings.Contains(md, "1 of 2 (1 errored)") {
		t.Errorf("markdown misses the errored run:\n%s", md)
	}
}

func TestOrchEvalPathWithin(t *testing.T) {
	for _, tc := range []struct {
		path, dir string
		want      bool
	}{
		{"/a/b/c", "/a/b", true},
		{"/a/b", "/a/b", true},
		{"/a/bc", "/a/b", false},
		{"/a", "/a/b", false},
	} {
		if got := pathWithin(tc.path, tc.dir); got != tc.want {
			t.Errorf("pathWithin(%q, %q) = %v, want %v", tc.path, tc.dir, got, tc.want)
		}
	}
}
