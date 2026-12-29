# ao task

Hand a task to Orchestrator and learn from the exit code whether the agent
really picked it up. Use it from scripts, from a coding agent outside
Orchestrator, or from an Orchestrator session, for example when a user says
"send this task to Orchestrator". In Orchestrator V2, a worker under an
orchestrator cannot start tasks.

By default the project's orchestrator receives the task, plans it, and starts
workers. With `--worker`, a single worker session takes it directly; use that
for a small, one-off change.

## Syntax

```
ao task start "<brief>" [flags]
ao task status <task-id> [--json]
ao task wait <task-id> [--until started|done] [--timeout <duration>] [--json]
```

## Who the task is from

A task you send to the orchestrator from inside an Orchestrator session is
recorded as that session's, not as the user's: the brief arrives starting with
`[from <session-id>]`, and the orchestrator may ask the user before spending on
it. From another computer it reads `[from <session-id> on <host-id>]` (`--url`
or a saved host) or `[via <session-id> on <machine>]` (a machine from `ao
hosts`). A person, including one typing in a session's terminal tab, sends the
brief unchanged.

When the work ends, the orchestrator is asked to send a session on its own
computer the outcome once, best effort: read it, don't reply, and don't rely on
it. Follow a Chat task with `ao task wait <task-id> --until done`; a terminal
(TUI) or Cloud task refuses that (exit `2`), so read `ao task status <task-id>`.

## Flags for `ao task start`

| Flag | Meaning | Default / Required |
|---|---|---|
| `-p, --project string` | Project id | `AO_PROJECT_ID`, then the registered project that contains the current directory |
| `--worker` | Give the task to one worker instead of the orchestrator | Off |
| `--agent string` | Agent for the worker (only with `--worker`) | The project's worker agent |
| `--base string` | Base branch for the worker (only with `--worker`) | The project's default branch |
| `--request-id string` | Retry id: run this again with the same id to get the first result, not a second one | None: each run is a new task |
| `--wait` | Wait until the task has started, failed, or needs the user | Off |
| `--timeout duration` | How long `--wait` waits | `120s` |
| `--json` | Print `{status, taskId, sessionIds, url, reason, fix}`, plus `agent`, `model` and `effort` once the session is read | Off |

Without `--worker`, `--agent` and `--base` are a usage error (exit `2`): the
orchestrator chooses agents and branches for the workers it starts. Set the
project's defaults with `ao project set-config <id> --worker-agent <agent>
--default-branch <branch>` instead.

`start` also prints the agent, model and effort the session got, and the
setting each one came from when it matches one, for example
`model: opus (project worker model)`. `agent default` means none is set, so the
agent uses its own. Without `--worker` the values come with no setting: the
project's orchestrator may have been running before the settings changed. With
`--json` each is `{value, source}`, for example
`"model": {"value": "opus", "source": "project worker model"}`; `source` is
empty when no setting matches, and an empty `value` has the source
`agent default` or `pending` (the model is not known yet).

With `--host cloud`, a new worker uses `--agent` first, then the project's
worker agent. A new orchestrator uses the project's orchestrator agent.
If neither the command nor the project names an agent, the CLI checks
valid default connections in order of preference, starting with `codex`,
then `claude-code`, `cursor`, and `opencode`. To use `agy`, select it in the
project settings or pass `--worker --agent agy`. A refusal for a named agent
ends the request. Reconnecting that agent may be necessary.

## Sending a task again

After a lost or unclear reply, run `start` again with the same `--request-id`
and brief: it reports the first `taskId` and sends nothing twice. The same id
with another brief is refused. If you passed no `--request-id`, `start` made one
and `fix` names it: pass that one. When the task went to another computer, `fix`
says to check there first, because an older version may ignore the id.

This also holds after the project's chat orchestrator is restarted or replaced,
because the new one keeps the conversation: `start` reports the first goal under
the new orchestrator's id and sends nothing. The old `taskId` still works, and
its `sessionIds` and `url` name the orchestrator that has the goal now. A goal
the agent never received moves to the new orchestrator. A goal the old one was
working on stays `failed`; if it is still wanted, check what was started for it
(`ao session ls --project <id> --include-terminated`), then send it with a new
`--request-id`. Follow a goal by its task id: the `session_wait` tool follows a
session, and on the ended orchestrator it reports only that the session ended.

With `--worker` the id names the session start instead, and one already used in
another project is refused.

A terminal (TUI) orchestrator cannot take `--request-id`: `start` exits `2`
without sending the brief, although an orchestrator that was not running has
been started by then. The command works without the flag. A brief over the
message limit is refused there with `MESSAGE_TOO_LONG`; see "Message length" in
`commands/send.md`.

Tasks with different ids are each accepted. Those waiting behind a running turn
reach the orchestrator together in one turn, and their task ids then share that
turn's status, workers and reply.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | With `--wait` or `ao task wait`: the task started (`running` or `done`). A one-shot read (`ao task status`, or `start` without `--wait`) also exits `0` while the task is `starting` or `queued`, so read `status` before treating it as started. |
| `1` | The task failed: the session could not start, or the agent's turn failed. Also a lookup that cannot succeed (for example a 404 for the session, during `ao task wait` too), or a status read that failed outside a wait; the output keeps the `taskId`. A transient read error (5xx, daemon briefly unreachable) does not end a wait: it polls again within `--timeout`. A failed status read does not mean the task failed or never started: check the id with `ao task status <task-id>` before submitting again. |
| `2` | Usage error: fix the command (for example pass `--project`). Prints nothing on stdout; with `--json` the error is the usual `{"error": ...}` line on stderr. |
| `3` | The task is waiting on the user, such as for an approval, or a terminal agent stopped without replying (it was stopped, for example with Esc, or its turn ended on an error such as a usage limit). Ask the user before you start the task again. |
| `4` | The task was submitted but the wait ended before it was confirmed: `--timeout` ran out (still queued, still starting, workspace setup unfinished, or running for under 5 seconds), or the wait was interrupted (Ctrl-C, SIGTERM, a calling agent's tool timeout). The JSON still has the `taskId`. Do not start it again; follow it with `ao task wait <task-id>`. If `fix` says the brief was typed into a terminal orchestrator but not submitted, submit it in that session first: waiting does not submit it. |
| `5` | Refused by the grant or the agent token: `reason` has `GRANT_REFUSED`, `AGENT_TOKEN_INVALID`, `SERVICE_KEY_FORBIDDEN` or `AO_TOKEN is not an agent token`. Do not retry; tell the user what was refused (`ao whoami` shows the grant). When the JSON has a `taskId` (always for `status` and `wait`; for `start` when the refusal came after the task was submitted), the task was submitted and may still be running. A refused `--dry-run` prints its `Refused.` verdict instead of a task. |

`status` in the JSON is `starting`, `queued` (accepted; the agent runs it after
its current turn), `running`, `done`, `failed`, or `needs_input`. A task counts
as started once its turn has finished, or has stayed running for 5 seconds. Use
a `--timeout` of at least `10s`. A status read that fails for a passing reason
(the daemon briefly unreachable, a 5xx) does not end a wait; it keeps polling
within `--timeout`. A task that was just created keeps its `taskId` even if its
first status read fails.

`--wait` and `ao task wait` confirm that the task **started**, not that it
finished: they return once its turn has run for 5 seconds. To wait until it
finished, run `ao task wait <task-id> --until done` (default `--timeout`
`30m`). It returns `done` with the orchestrator's final reply (`reply` in
`--json`), or `failed` or `needs_input` as soon as one appears; a timeout
exits `4`. It needs a Chat session on this computer or a remote host: it
exits `2` on Orchestrator Cloud or for a terminal (TUI) task, and `1` on a host
too old to record which turn a worker report was delivered into (update the
host). After exit `4`, run the same `wait` again, never `start`; if no task id
came back at all, see Sending a task again.

Over MCP, the `session_wait` tool with `until: "done"` uses the same rule for
the session's latest task. Each session in its answer has `taskStatus`,
`reason`, `fix` and, when done, `reply`. One call waits at most 110 seconds;
on `timedOut: true`, call it again.

`ao task status` works for Chat sessions, which report turns, and for terminal
(TUI) sessions whose agent records its turns (Claude Code does; `ao session
history <id>` shows them). There a task reads `done` once its turn is recorded
with a reply, even if it finished between two polls. A terminal session whose
agent records no turns only shows idle or working; check it with `ao session
get <id>`.

If a terminal agent's turn records no reply and the agent has been back at its
prompt for about 20 seconds, the task reads `needs_input` (exit `3`): the turn
was stopped (for example with Esc) or ended on an error, such as a usage limit
or a failed request, that the agent shows only in its own session. The history
does not say which. Until then the task reads `starting`, so a wait does not
report it as started. Open that session (`fix` names it) to see what was done,
and start a new task only for work still missing. The task keeps reading
`needs_input` after the session records later work (for example a "continue"
typed after the stop): that later turn is not proof the task was done, so check
the session and decide.

For a terminal orchestrator, `done` confirms its own turn only: its history
has no records of the workers it started, so check those with `ao session ls
--include-terminated` (finished workers are hidden without it).

A message that reaches a terminal Claude Code orchestrator while it works on a
task leaves that task's record alone: the task reads `done` at the end of the
turn, and that one reply can answer the new message too.

A task that arrives while a terminal orchestrator is busy is never recorded, so
its id is never confirmed: it stays `starting`, and waiting again does not help.
A session's brief that quotes a whole session delivery, opening and closing
tag, is not recorded either. If a task stays that way, open the session in the Orchestrator
app and look at what it did before you send the task again.

A terminal orchestrator that was just started gets about 15 seconds to boot
before the brief is typed into it. If the brief still lands in its terminal
unsubmitted, the command exits `4` with the task id: open that session, submit
the brief, then follow it with `ao task wait`. Do not start the task again.

For a task sent to a Chat orchestrator, the status covers the workers the
orchestrator started for the task, not just its own turn:

- `needs_input` if any of those workers needs the user;
- `running` while the orchestrator or any worker is still working (the reason
  names the busy workers);
- `failed` if a worker failed after the orchestrator finished its turn;
- `done` only when the orchestrator's turn and every worker have finished, no
  report from those workers is still on its way to the orchestrator, the
  orchestrator turns those reports started have finished (their workers
  count too), and none of these sessions has a background task running.

A Chat agent that a finished background task wakes works with no turn. While
one of these sessions does, the task stays `running` (`the agent is working on
it`), and it does for a few seconds after a background task ends, and after a
restart until the daemon has attached to the chat again. Such work stops
counting after 30 minutes, so a session stuck as working cannot hold a task
open for good.

A woken agent's approval or question, or an `ask_user` question still open after
its turn ended (the task's own turn too), reads `needs_input` (exit `3`), with
the session to answer in named in `fix`. So does an `ask_user` question asked in
the task's own running turn, and one a finished worker left open while other
workers still work. It lasts until the request is answered
or withdrawn, or its agent is gone, whether or not another turn is running in
the task's own chat meanwhile. An `ask_user` question the chat can no longer take
an answer for, as after a restart that kept its agent running, is not counted. A
decision call is not such a request. In the
chat of the session the task was sent to, a request belongs to the turn that last
started before it: asked after a later turn of other work, it counts for that
work and not for this task.

A question answered after its turn ended reaches the agent as a new message. The
turn that takes it counts for the task that asked, with the workers it starts:
the task reads `queued` while that answer waits for its turn, then `running`. A
session read by its id alone gives that task until the answer has been acted on,
though later turns ended first. A newer task that is running or waiting its turn
is read instead, unless the answer's turn waits for the user. If the answer's
turn failed or was stopped, that task reads `failed` until a newer task or answer
follows. A question skipped or withdrawn starts nothing.

A worker the agent starts while it works with no turn also counts for the turn
that last started before it, with that worker's reports. So if a newer task was
sent before a background task of this one woke the agent, the worker counts for
the newer task. One started before any turn counts for none.

Each worker is read at the turn it is running now (otherwise its latest), so
follow-up work the orchestrator sends it (such as review findings) keeps the
task `running`, and an approval pending on the running turn, or an `ask_user`
question asked in it and still open, reads `needs_input` even when a follow-up is
queued behind it. A question an earlier turn of that worker left open does not
count while a later one of that worker runs. A worker that cannot be read keeps the
task `running` rather than letting it read `done`. A worker
deleted for good counts as the goal's swarm record last read it: finished, or
failed. Work it did after that record ended does not count. One the record never
read keeps the task `running`. If the
orchestrator's turn was retried, only the current attempt's workers can fail
the task. Workers that already existed before the task are not tracked: nothing
records which of them the orchestrator messaged for it. A worker in another
project counts by its own turns; its reports go to that project's orchestrator.

Workers the orchestrator queued in the backlog (`ao task add`, or `ao spawn`
with `--queue` or `--queue-if-full`) count for the task too, in any project.
While one is still `queued` or `starting` the task stays `running`, and a queued
task that `failed` or `expired` fails it with the task's reason. Removed tasks
are ignored. One queued by an earlier attempt still counts until it finishes,
but its failure does not. A task queued while the daemon could not name the one
running turn that sent it is not counted.

An agent-token caller cannot list the backlog, so the daemon reads it for the
task and reports state only: no queued name, brief, backlog id, launch error or
count, and a failure reads `a queued worker did not start`. A queued worker in a
project the token does not cover is never named: the task stays `running` until
that worker's session ends.

A terminal (TUI) worker is read from its recorded turns the same way. One whose
agent records no turns never reads `done`, so the task stays `running`; check
that worker with `ao session get <id>`.

A Chat orchestrator may ask the user before it starts a team for a task, with a
decision call (reference `goal-staffing`) whose options are "Start the team" and
"Do not start". That call keeps the task open after the orchestrator's turn ends:

- `needs_input` while the call is unanswered. Answer it in Decisions.
- `queued` once it is answered to go ahead, until the answer reaches the
  orchestrator; then the turn that got it, and the workers that turn starts,
  count for the task as above.
- `failed` after "Do not start" or a dismissal with no worker started. Changing
  the answer to "Start the team" opens the task again.
- `failed` if the orchestrator is archived or replaced while the call is
  unanswered, or before the answer reaches it, with no worker started. A later
  answer is sent on marked stale and starts nothing, as is one for a task whose
  turn was stopped.

A waiting task has no running turn, so Stop cannot stop it: answer "Do not
start", dismiss the call, or end the orchestrator. A host too old to record which
turn asked reads the task `done` when that turn ends.

## Reading the result

- `fix` is set when the cause is known. For `needs_input` it names the session
  that owns the pending request: the orchestrator when its own turn asks, or
  the worker when a tracked worker asks. Answer in the session `fix` names;
  don't assume it is a worker. When a tracked terminal worker stopped without
  replying, there is no request to answer: `fix` gives that worker's own
  recovery, then says to keep following the task. When the agent is not signed in, it is
  the agent's own login command, for example ``run `claude auth login`, then
  retry``. Show it to the user; signing in is theirs to do.
- `taskId` is the worker's session id, or `<orchestrator-session>:<turn>` for a
  task sent to a Chat orchestrator. A terminal (TUI) orchestrator's task id is
  `<orchestrator-session>:tui-<unix ms>-<length>-<hash>`: the first turn that
  session recorded from when the brief was sent that carries this brief.
  Other work recorded after the send is never taken for the task, and session
  activity alone never confirms it. A very long brief is recorded shortened.
  The brief's first record wins: once a complete record of it appears, an
  earlier shortened record that agrees with it is its turn, and shortened
  records that disagree were another brief. Without a complete record, if two
  different shortened records match it, the task stays `starting` rather than
  guess, so check the session. `taskId` is empty when no task id could be reported. That
  is not proof that no task exists: if the reason says the daemon accepted the
  task without a turn id, or that delivery could not be confirmed, the task may
  still run, so check the session (`ao session history <id>`) before starting it
  again.
- `sessionIds` lists the session that runs the task and any workers the
  orchestrator started for it; their state is part of `status`.
- A task that finished stays `done` after its session or a worker is archived
  (normal cleanup after a merge). Only a session archived before its turn
  finished makes the task `failed`.
- A chat task id whose turn is not in the session's history (a typo, or an id
  from another session) fails once the CLI has read back to the start of that
  history; before that (a long history beyond its paging limit) it reads
  `starting` and a wait times out with exit 4. Check the id `ao task start`
  printed.
- A terminal session is judged by its recorded turns when its agent records
  them. Without them it is never `done`: if `ao task wait` sees a terminal
  worker (followed by its session id) working and then back at its prompt, it
  reports `running` (started), because that work may predate the task; check
  the session with `ao session get <id>`. A terminal orchestrator's task is
  never confirmed that way: activity cannot show that it took the brief.
  Without a matching recorded turn the status follows the session: a blocked
  session reads `needs_input` (check it for an approval prompt), an exited or
  archived one reads `failed`, and otherwise it stays `starting`, so the wait
  can end with exit `4`.
- If the reason says delivery could not be confirmed, check
  `ao session ls --project <id> --include-terminated` or `ao session history <id>`
  before starting the task again, so it does not run twice.
- For the PR a worker opened, run `ao session get <id> --json` on the ids in
  `sessionIds` and read `session.prs[].url`.

## Examples

```bash
# Send a task to the project's orchestrator and wait until it has started
ao task start "Fix the failing login test" --wait --json
```

```bash
# A small one-off change for a single worker on a specific agent
ao task start "Bump the lodash version" --worker --agent codex --wait --json
```

```bash
# Check on a task later
ao task status my-app-orchestrator:7a1f0c2e --json
ao task wait my-app-3 --timeout 5m
ao task wait my-app-orchestrator:7a1f0c2e --until done --json
```

## Project backlog

Manage the durable backlog that Orchestrator schedules for registered projects on this machine. Its concurrency settings count only sessions started from the backlog. Manual starts and issue intake use separate capacity. Issue intake does not also start a ticket that is queued, starting, running or finished in the backlog.

### Queue a task

```bash
ao task add --project <project-id> --prompt <instruction> [flags]
```

| Flag | Meaning | Default / Required |
|---|---|---|
| `--project string` | Registered project id | Required |
| `--prompt string` | Instruction for the worker | Required |
| `--name string` | Short display name | - |
| `--priority string` | `urgent`, `high`, `normal`, or `low` | `normal` |
| `--issue string` | Tracker issue id | - |
| `--agent string` | Agent harness override | Project worker default |
| `--model string` | Agent model override | Project worker default |
| `--effort string` | Reasoning effort override | Project worker default |
| `--expires duration` | Maximum wait, such as `12h` or `7d` | `7d` |
| `--json` | Print JSON | - |

```bash
ao task add --project agent-orchestrator \
  --name "Fix flaky test" --priority high \
  --prompt "Diagnose the failing race test and open a focused PR."
```

### List tasks

```bash
ao task ls [--project <project-id>] [--all] [--offset <n>] [--json]
```

`--orchestrator <id>` is the same as `--project <id>`.

By default, the list shows live queue work. `--all` also includes finished, failed, removed, and expired tasks. Capacity summaries are per project and per machine.

A `starts held` line says why a project's next task is not starting: the machine is critically low on memory, or the account that task would run on (the agent's default account) has used its limit. The tasks behind it wait too. A hold is not a failed attempt, so do not remove and re-add the task; starts resume by themselves. For an account hold, the person can change the default account or wait for the reset.

Each page shows up to 500 tasks. If more are available, the output shows the
next `--offset` and JSON output includes `nextOffset`. Repeat with the same
filters. Offsets follow the current order, which can change as tasks move.

### Remove a queued task

```bash
ao task rm <task-id> [--json]
```

Only queued tasks can be removed. If a task already started, end its linked session instead.

If the session that queued a task is deleted before launch, the task fails
and stays in history so a current session or a person can re-add it.

### Move a queued task forward

```bash
ao task bump <task-id> [--priority urgent|high|normal|low] [--json]
```

Without `--priority`, the task moves to the front of its current priority band. With it, the task moves to the front of the selected band.

Use these commands with a machine's daemon. The backlog is unavailable on
Orchestrator Cloud and to agent-token callers; their task status still counts
queued workers (see above). A backlog id from `add` is
used with `ls`, `rm` and `bump`. Once started, follow its linked session.
