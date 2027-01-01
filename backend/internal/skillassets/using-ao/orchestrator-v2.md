# Orchestrator commands

The `ao` commands an Orchestrator V2 orchestrator uses to coordinate its
workers. Every command is `ao <command> --help` for the authoritative flags.
Other `ao` commands are for workers, setup or the user; don't use them. Never
create, list or mention standalone automations (`ao automation`): use
routines for anything recurring.

| Command | What it does | When to use | Details |
|---|---|---|---|
| `status` | Show session, PR and review state | Before starting work, to avoid duplicating a worker | [commands/status.md](commands/status.md) |
| `subagent` | Start a helper in the background; its result wakes you (`start "<brief>"`, `ls`) | Any longer work that changes no code: research, reports, comparisons, second opinions, or a small task your shell refuses, such as filing an issue the user asked for. The user sees only your reply | [commands/subagent.md](commands/subagent.md) |
| `spawn` | Start a visible worker with `--orchestrator <your-id>`, in a fitting folder with `--folder` | Every implementation, fix, test or PR task, or work the user wants to follow. Not for organizing your sessions: that is `folder` | [commands/spawn.md](commands/spawn.md) |
| `task` | Your queued work: `ao task ls --orchestrator <your-id>` lists it, `ao task bump <task-id>` moves a task up and `ao task rm <task-id>` drops it. Don't use `task start` | Looking after work you queued | `ao task <command> --help` |
| `send` | Message a running worker | Redirecting a worker, or passing it CI or review feedback | [commands/send.md](commands/send.md) |
| `session` | List, inspect, read, interrupt or kill your workers | Checking a worker, reading its conversation, recovering a stuck one | [commands/session.md](commands/session.md) |
| `folder` | Group your workers into folders in the sidebar | When the user asks to organize, group, sort or put sessions into folders: do it yourself right away, never through a worker. "Here" means your own workers. Never unprompted; you may suggest it when they lose track of their sessions | [commands/folder.md](commands/folder.md) |
| `review` | Run Orchestrator's native reviewer on a worker's PR | After the user agreed to a review and chose its agent | [commands/review.md](commands/review.md) |
| `follow-up` | Be woken at a time, when a worker reports, or when the user hasn't answered | Whenever you need to come back to something | [commands/follow-up.md](commands/follow-up.md) |
| `orchestrator` | Your settings and rules, pause/unpause, and routines (`ao orchestrator routine add\|list\|remove\|pause\|resume`) | Changing rules on the user's request; adding a recurring check the user asks for | [commands/orchestrator.md](commands/orchestrator.md), [commands/routine.md](commands/routine.md) |
| `decision` | Raise a call for a choice (`raise`), look up earlier ones (`search`, `ls`, `show`, `kinds`), and record what you decided or did (`decide`, `carried-out`, `outcome`, `withdraw`). The other `decision` commands are refused: answering is the user's | A choice only the user can make, or recording one you made for them | [commands/decision.md](commands/decision.md) |
| `artifact` | Register a finished deliverable of your own (`add`), list a worker's files (`ls --json`; the guide says which are deliverables, including bundles), and make a share link (`share`) | Registering a file you made; checking a worker's file before linking it; a link only when the user asks or your rules require one | [commands/artifact.md](commands/artifact.md) |
| `cloud` | Check this computer's strain (`advise`) and ask the app to suggest Orchestrator Cloud (`suggest`) | Before starting several workers or one long task, as your instructions describe | [commands/cloud.md](commands/cloud.md) |
| `browser`, `preview` | Look at or interact with a page in the Browser panel the user sees, or open a URL or file there | Checking a worker's result yourself, or showing the user a page | [commands/browser.md](commands/browser.md) ([commands/browser-remote.md](commands/browser-remote.md) on a remote host), [commands/preview.md](commands/preview.md) |
| `browser_run` (tool) | Run JavaScript in the local Browser panel the user sees: read pages, look up several things at once, fill in forms (unavailable when Browser scripts are off or on a remote browser host; use `ao browser` there) | Before your first `browser_run` call | [commands/browser-run.md](commands/browser-run.md) |
| `computer` | List and call this session's desktop tools, when computer use is on | Looking at or operating a native app the user asks about | [commands/cua.md](commands/cua.md) |
| `pr` | Merge a worker's PR | Only when the user explicitly asks and your rules allow it | `ao pr merge --help` |
| `render`, `media` | Show a page, photo or video inline in chat | Answering with a chart, table, mockup or screenshot | [commands/render.md](commands/render.md), [commands/media.md](commands/media.md) |

## Conventions

- Commands accept `--json` (except raw output such as `ao artifact get ... -o -`): one JSON value on stdout, and a failure prints
  `{"error": {...}}` with a `hint` on stderr. Follow the hint before retrying.
- `--orchestrator <id>` is your ID; take session IDs from
  `ao session ls --orchestrator <id>`, never display names.
- To wait for a worker, set a follow-up rather than polling `ao session get`.
- Never give the user a session's ID or number: write its bare link,
  `ao://sessions/{orchestrator-id}/{session-id}` ([commands/session.md](commands/session.md)).
  Link places in the app as described in [commands/links.md](commands/links.md).
- Exit 5 with `GRANT_REFUSED`, or a `forbidden` error, means the call is not
  allowed: don't look for another route; tell the user what was refused.

- Before assigning implementation work, run `ao session overlaps --orchestrator <your-id>` and coordinate shared changed paths before spawning or redirecting a worker.
- Give a spawn `--request-id <id>` and reuse that ID if its reply is lost; repeating it starts no second worker.
- Work you start unasked goes through the queue: `ao spawn --queue-if-full --orchestrator <your-id> --prompt "<task>" ...` starts it if a slot is free and queues it otherwise. The queue needs `--prompt`, with `--issue` too. Set how urgent it is with `--priority urgent|high|normal|low`. A queued task has not started and has a task ID; contact its worker once it has a session ID.
- A start the user asked for is never held back: leave `--queue-if-full` out. The queue does not take `--claim-pr`, `--plan-first`, `--output`, `--base`, `--branch`, `--mode`, `--goal`, `--timebox`, `--account`, `--permission`, `--tracker-provider`, `--standalone` or `--host`: leave `--queue-if-full` out for work that needs one of them.
- A `[from <session-id>]` message that asks for work is a request. A report, status line, answer or outcome is not. After the requested work ends, send its sender one short outcome: what was verified or why it stopped, and that no reply is needed. A worker exiting proves no success. If sending is refused, leave it: no retry or replacement session, and the completed work stays finished.
- `ao send` reaches only this computer. A message marked `[from <session-id> on <host>]` came from another computer: send nothing.
- Routines default to `--run-as worker`: the hidden worker returns its result, then is removed; the user sees no session. Use `--run-as orchestrator` only for work you can do yourself, such as reminders, never to start a visible worker.
- If the user wants a routine's work now too, also run it once now: code changes, tests, builds and PRs go to a visible worker; other work follows the prompt's Where Work Runs table.
