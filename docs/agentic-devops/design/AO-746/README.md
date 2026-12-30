# AO-746 service performance walkthrough

The rollout-switch wording in steps 3–6 is superseded. Those behaviors ship active after QA and release approval. Step 7 profiling stays opt-in. Step 8 lab cleanup stays explicitly invoked.

Follow one operator through the eight steps in order. Laptop figures come from the cited tickets. Desktop Mac figures come from the telemetry sample or the read-only checks in the appendix. The two computers ran different workloads. “Mock” labels proposed output. Targets apply to an isolated Mac lab unless a computer is named. Measurements use [checks A–G](#appendix-measurement-recipes).

| Step | Today | Proposed |
| -- | -- | -- |
| 1. Install and open | Installer starts the service, then the app replaces it | Installer stages the build and the app starts it. Headless install starts it once |
| 2. Start the service | Kept reviewers can start with no review pending | Adopt live reviewers and recover work already in flight. Leave settled, stopped reviewers parked |
| 3. Wait a minute | The radar runs Git across open worktrees | Scan hot worktrees promptly. A bounded slow pass still catches hand edits |
| 4. Finish a review | A finished reviewer can stay up | Stop an eligible idle reviewer and restore its conversation on the next review |
| 5. Read the service log after a week | The app's output file keeps growing | Keep a bounded current and previous file, including early crash output |
| 6. Check old data after a week | Raw events, the update copy and unused host folders accumulate | Expire eligible data while keeping chat history, rollback within its window and resumable hosts |
| 7. Find what is busy | The profile URL returns 404 | CPU and heap profiles on loopback when enabled. No profile on LAN |
| 8. Finish a test run | Lab services and files can outlive their test | List and end registered labs, reclaim owned scratch files and keep evidence |

## Step 1. Install a build and open the app (AO-714)

**Do:** In a disposable macOS account or VM, seed a known prior host-backed install with a working LaunchAgent and verify that the app is configured to use the host daemon. Start both matched cases from that fixture. Run `scripts/install-build.sh` in one case and `scripts/install-build.sh --no-launch` in the other. Also open the app over a running older build. Exercise the clean app-only install separately. Without host-daemon configuration, the current installer skips host setup and `--no-launch` leaves the service stopped.

**Today** — Laptop, AO-714, condensed lifecycle excerpt. IDs omitted.

```text
daemon_start
app_start
daemon_replace trigger=startup via=run_file forced=false ownership=replace decision=graceful_shutdown_then_spawn
daemon_shutdown_begin cause=requested stopAgents=false
daemon_spawned keepAlive=true
daemon_ready startupMs=1204
```

The replacement also emitted `daemon_start`. AO-714 counted two starts for one laptop install. The desktop Mac scout found 11 same-version replacements among 71 starts, across 14 days. Equal version strings are only a build proxy.

**Proposed (mock):**

```text
[install] Launching…
app_start
daemon_spawned keepAlive=true
daemon_start
daemon_ready
```

App open: one new start expected. With `--no-launch`: one headless start expected, with no `app_start`. If an older service is still running when the app opens, expect the existing replacement sequence and one new start. Line order across files is illustrative.

**Measured:** A, count new `daemon_start` records between install and ready, and check the launcher branch and ownership events. Laptop baseline: 2 for AO-714's install. Lab target for the matched host-backed cases: 1 start per install in each branch and a ready service. Run the old-build case and inject a failed desktop start in the disposable account or VM to verify that rollback remains available.

**Switch:** Plain fix, reverted by one revert. The installer chooses a single starter and the desktop retains its browser token and quit ownership checks.

**Implementation notes:** Stage and point `current` at the new host without activating the LaunchAgent on this Mac path. Preserve host links, launch environment and prior release. `--install-only` rejects `--upgrade`. The current start-and-ready rollback loop follows launchd bootstrap. The desktop-start branch needs an explicit readiness and rollback handoff so a failed desktop start leaves the previous build recoverable. See `scripts/install-desktop-app.sh:218`, `scripts/setup-self-hosted.sh:41`, `:289`, `:368`, `:418` and `frontend/src/main.ts:3003`.

**Open:** None.

## Step 2. Start the service and take back work in flight (AO-721, AO-719)

**Do:** Start the lab service with a kept stopped reviewer whose run settled, a live reviewer host, and a recoverable in-flight chat review. Resume a worker chat that requires full history.

**Today** — Laptop, AO-721 and AO-719. Exact log messages with fields omitted.

```text
INFO daemon listening
DEBUG Claude launch prepared
WARN reviewer chat recovery deferred
```

Laptop: 7 reviewer launches in 13 seconds with no review in progress, plus 2 deferred warnings. The later fate of those warnings is unknown. Laptop: 16 dedicated Claude adapters among 18 live Claude agents after restart. Desktop Mac scout: 0 reviewer launches in 16 covered 60-second windows. Other windows lack coverage. Sources: `backend/internal/httpd/server.go:172`, `backend/internal/adapters/chatdriver/claudeacp/driver.go:195`, `backend/internal/daemon/daemon.go:2157`.

**Proposed (mock):**

```text
INFO daemon listening
[lab observation] settled reviewer: 0 host or agent launches (expected)
[lab observation] live host: adopted, same process
[lab observation] recoverable in-flight review: brought back
[lab observation] full-history worker: dedicated Claude adapter
```

The in-flight case follows existing boot settlement. A queued or launching run that lost its trigger does not become a running review merely because a host can start. A failed probe is an error, not proof of a dead host. A later trigger can still restore the stopped review.

**Measured:** B, count launch lines by the exact ID in the log's `sessionID` field within 60 seconds of listen, and use C for run states and G for process identity. The field contains the provider host ID for a reviewer and the ordinary session ID for a worker. Keep the settled stopped reviewer, live reviewer, recoverable reviewer and full-history worker counts distinct. Laptop baseline: 7 idle launches in the cited start. Lab target: 0 for settled stopped reviewers, same-process adoption for the live host, and successful settlement for a recoverable running review. Verify explicit retry still restores a stopped review. AO-719 target is full history with the same adapter selection. The laptop's adapter ratio describes the observation, with no new ratio target.

**Switch:** Plain fix, reverted by one revert. Recovery keeps its existing live and active cases. The AO-719 comment has no behavioral switch.

**Implementation notes:** Gate relaunch inside boot recovery while holding the worker lock. Match a run by review ID, with the existing same-harness fallback only for an unbound run. Keep explicit restore and trigger available. Put the AO-719 explanation beside `sharesClaudeHost`: a full replay overflowed the shared host's 32 MiB backlog in the historical reproduction, and shortening it lost verification or imported history. Dedicated replay can backpressure. See `backend/internal/review/review.go:1436`, `backend/internal/review/run_lifecycle.go:335`, `:1306`, `backend/internal/adapters/chatdriver/claudeacp/driver.go:248` and commit `95c23fa329`.

**Open:** None.

## Step 3. Let the agents idle, then edit a file (AO-720)

**Do:** In the lab, warm the radar with at least 80 open worktrees and at most 2 live agents. Wait one quiet minute between cold passes. Then make an unstaged hand edit in a stopped worktree, and separately have two live agents edit the same file. Use a disposable file and compare against an identical run on the old build.

**Today** — AO-720, laptop. The notice template is from `backend/internal/service/session/overlap_notices.go:897`, with the session and file redacted.

```text
at least 478 Git children in 66 s, 86 open, 2 live (laptop)
Collision radar: session <redacted> also changed these files:
<redacted>

Coordinate before editing or merging overlapping work.
```

desktop Mac scout: at least 55 Git children in 60 seconds, 18 open, 7 live hosts in a nearby sample. Fresh desktop Mac sample: 79 Git children among 92 direct children in 60 seconds, with 17 open sessions in a nearby read. Live-host count for the fresh sample is unknown. The two computers have distinct workloads. Both samples can miss short processes.

**Proposed (mock):**

```text
[lab observation] fast pass: 0 Git commands for unchanged inactive worktrees (expected)
[lab observation] next slow pass: unstaged hand edit found
[lab observation] live/live edit: both sessions receive the current Collision radar notice
```

Keep the current 30-second live polling interval and 15-second metadata coalescing interval (source defaults), including degraded-watch coverage. Proposed slow-pass bound for the lab is 5 minutes to start a scan on each eligible cold root, plus the measured scan and delivery time. Use an independent deadline even in a busy project. Treat unknown liveness and failed watches conservatively. Keep explicit overlap reads fresh.

**Measured:** D for sampled Git children, B for proposed scan attribution and notice timestamps in the lab. Laptop baseline: at least 478 Git commands in 66 seconds, all observed direct Git children. Lab target: 0 unchanged inactive fast-pass Git commands in the warmed minute, and live/live notice latency no worse than the matched old build. Timestamp edit and both deliveries in each lab run. Record actual cold-pass delay including a hand edit immediately after a cold scan, with the proposed bound above. A process census alone cannot attribute a Git child to a pass or worktree.

**Rollout:** Adaptive scanning ships active after QA and release approval.

**Implementation notes:** Track per-root dirtiness, liveness, last scan time and reusable snapshots in the background radar. The existing metadata notification has no root and sees HEAD/index only. Carry a root on the signal or widen to uncertain roots, and count work by pass for QA. Reuse indexed nonterminated rows and the reaper's liveness observations. See `backend/internal/workspacewatch/gitmeta.go:16`, `:86`, `backend/internal/service/session/overlap_notices.go:24`, `:96`, `:624`, `backend/internal/service/session/overlaps.go:46` and `backend/internal/storage/sqlite/queries/sessions.sql:419`.

**Open:** None. Five minutes is the proposed cold-pass design target.

## Step 4. Finish a review and start the next one (AO-722)

**Do:** In the lab run `ao review trigger "$worker"`. Wait for the verdict to settle, let the reviewer sit idle, then run that command again. Repeat with a queued run, a verdict still posting and a human message accepted by the reviewer while the clock expires.

**Today** — AO-722, laptop ticket summary.

```text
Review settled. Reviewer still running.
About 6 processes and 290 MB per live Claude agent (laptop).
```

There is no ordinary completed-review stop path in the cited lifecycle. The desktop Mac scout measured 187 repeat gaps, median 7.8 minutes, and saw 0 live reviewer hosts at inspection. The gaps do not establish host uptime.

**Proposed (mock):**

```text
INFO stopping idle reviewer idleFor=30m
[lab observation] reviewer processes: 0 (expected), verdict still present
[lab observation] next trigger restores the earlier conversation and posts a verdict
[lab observation] queued run, unsettled verdict or accepted chat still needs this host: stays up
```

30 minutes (decided for this Mac path) starts after the latest run/delivery or accepted chat work settles. Recheck under the worker lock and the controller gate alongside accepted sends, queued turns and provider work. Keep the host if eligibility or ownership is uncertain. A draft in the text box has no durable backend signal. Protecting unsent text as activity would require a desktop signal or lease.

**Measured:** B/C/G, pair run settlement and accepted chat activity to confirmed stop and next launch in a matched lab. Laptop baseline: no timed stop, about 6 processes and 290 MB for a live agent. Lab target: confirmed stop on the first eligible sweep after 30 minutes and zero stops in the guarded cases. Desktop Mac scout estimate at this placeholder: 11.29 reviewer-hours/day potentially saved, and about 1.93 extra cold starts/day at its observed load. Neither figure measures realized savings.

**Rollout:** Reviewer idle stop ships active after QA and release approval, independent of Developer Mode and worker idle sleep.

**Implementation notes:** A reviewer-specific idle rule with a chat-activity guard and stop confirmation. Reuse the run matcher, `StopForOwner` and the trigger restore seam. Clear only the handle confirmed stopped and keep review, verdict and provider conversation. See `backend/internal/review/run_lifecycle.go:335`, `backend/internal/review/review.go:1520`, `backend/internal/service/chat/service.go:2117`, `:2672` and `backend/internal/service/review/review.go:979`.

**Open:** None. The recorded choice was “30 minutes, always.”

## Step 5. Find the app's service log after a week (AO-715)

**Do:** Run the app in keep-alive mode in a disposable macOS account or VM. The app capture path uses the home directory, so redirecting only the service data and run files is insufficient. Feed enough output to roll the app log. In a separate run emit a known stderr marker before structured logging starts, crash, and restart once.

**Today** — AO-715, laptop ticket. Sizes are for the laptop.

```text
~/.ao/daemon.log         1,544,375,606 bytes
~/.ao/data/daemon.log   3.7 MB
~/.ao/data/daemon.log.1 16 MB
```

desktop Mac fresh check: app log 4,030,885,963 bytes, no app `daemon.log.1`. The structured service log already rolls.

**Proposed (mock):**

```text
~/.ao/desktop-daemon.log    <=16 MiB (expected per lab file)
~/.ao/desktop-daemon.log.1  <=16 MiB (expected per lab file)
[lab stderr fixture] startup crash
```

Read the marker in either file after one restart under the cap. Confirm logging still works after Electron quits and verify behavior at the cap with an oversized write. Crash history follows the rolling retention limit after subsequent output.

Fresh installs and upgrades use the new log paths in app state. Leave the legacy `~/.ao/daemon.log` intact. Any later one-time manual removal requires separate human approval after release.

The cap requires file locking, so on filesystems without it the active log grows as before and each drain warns once that the cap is off.

**Measured:** B/E, stat both app log files during sustained writes and search their bounded tails for the marker after restart. Laptop baseline: 1.54 GB app file. Desktop Mac baseline: 4.03 GB app file. Lab target: at most 32 MiB total for the two files and the startup marker still readable after one restart in the fixture.

**Rollout:** Desktop log rotation ships active after QA and release approval.

**Implementation notes:** A rolling sink that owns raw stdout/stderr from before daemon initialization and outlives Electron, such as a detached drain. Reuse the size and rollover behavior from `backend/internal/daemon/log_file.go:14`. The append descriptor at `frontend/src/main.ts:3275` keeps writing to its old inode after rename. A pipe owned by Electron also breaks keep-alive when Electron exits (`:3260`). Launchd's headless stdout/stderr paths are separate (`scripts/setup-self-hosted.sh:385`).

**Open:** None.

## Step 6. Check old data after a week (AO-514, AO-717, AO-716)

**Do:** In a lab, cross each approval window with both eligible and protected fixtures. Restart into a healthy migrated build, check the log and file metadata, then restore an old resumable chat. Test a recent update copy, uncertain rollback state, and an upgrade that cannot make the required copy for lack of space. Close a side chat and archive a reviewer in the lab.

**Today** — Laptop tickets, distinct measurements on that computer.

```text
AO-514 raw events + indexes: 12.69 GiB, 95.1% of event rows from ended sessions
AO-717 update copy: 20,740,825,088 bytes
AO-716 chat-host folders: 4,854, two held host.json
```

desktop Mac fresh check: DB 4,305,084,416 bytes, copy 4,896,526,336 bytes, 9,151 host directories including 9 descriptors. A descriptor alone is not a liveness check. The desktop Mac scout estimated 1.65 GiB raw payload retained and matched only 2 timed restores.

**Proposed (mock):**

```text
DEBUG provider events pruned rows=<eligible rows>
INFO expired update database copy removed bytes=<copy bytes>
INFO orphan chat host folders removed count=<verified folders>
```

* **Raw events:** 7 days after session end (decided for this Mac path). Never prune open sessions. Prune only eligible raw payloads in batches. Keep visible activities, messages, turns, search/history and usage. Protect active branches, resumable owners, kept reviews, auth/repair evidence still in use and entry keys so restoring a session cannot duplicate messages. The owner gives up historical reprojection from payloads that are actually removed. Reclaim free pages separately. The DB file need not shrink immediately.
* **Update copy:** After 7 days on the new version (decided for this Mac path), remove at a healthy service start and log bytes freed. Record the first verified healthy start with the migrated DB and running build identity. Copy mtime can date the copy but cannot prove the new build ran successfully or that nobody went back. If an intervening older build is detected, reset the window on the next verified new-version start. If continuity cannot be established, keep the copy. Keep younger copies and all other backups. Preserve legacy, untracked copies, including the two baseline copies above, because their upgrade history is unverified. Preserve the existing fail-closed low-space check before migration.
* **Host folders:** Remove confirmed permanent closes and verified startup orphans. Keep live or ambiguously owned hosts, held locks, launches in progress, resumable session folders and stopped but kept reviewers. Retain `acp-prompt.journal` and `background-tasks.json` when resumption needs them. Recheck under host ownership immediately before removal.

**Measured:** B/C/E, compare bounded samples and file sizes in the lab, and enumerate retained fixture folders. Laptop baseline above. Lab targets: 0 eligible fixture payloads after maintenance and protected data still usable, 0 bytes at the expired copy path after a healthy eligible start, and 0 verified orphan folders after cleanup. Keep recent, legacy and uncertain copies and protected directories. Exercise rollback while the copy is protected, then separately verify that rollback resets the expiry window and that the eligible tracked copy expires. Compare DB and WAL bytes separately during incremental reclaim. No immediate total DB size target is supported by the sample.

**Rollout:** The three retention behaviors ship active after QA and release approval. Recovery of deleted data requires a separate recovery copy where available.

**Implementation notes:** Eligibility checks specific to the raw archive, durable healthy-start and rollback evidence, a troubleshooting line that the documented way back expires after seven days on the new version, and an owned host-directory sweep after reconciliation. Reuse bounded prune and vacuum, migration copy metadata, and host locks. See `backend/internal/storage/sqlite/queries/conversations.sql:1155`, `:3026`, `backend/internal/storage/sqlite/queries/review.sql:402`, `backend/internal/adapters/telemetry/localsqlite.go:148`, `backend/internal/storage/sqlite/database_copy.go:27`, `frontend/src/docs/content/troubleshooting.mdx:43`, `backend/internal/adapters/chatdriver/persistenthost/host.go:553`, and `backend/internal/session_manager/workspace_cleanup.go:660`.

**Open:** None. The recorded choices were “7 days” and “After 7 days on the new version.”

## Step 7. Ask why the service is busy (AO-713)

**Do:** In the lab, start with proposed `AO_PPROF=1`, run F against loopback, then collect CPU and heap profiles using the same port. Restart with the switch absent and repeat the status check. In a paired lab, send the same path to the LAN listener using a valid credential.

**Today** — Desktop Mac, fresh loopback read. AO-713 laptop evidence found no Go profile handler.

```text
GET /debug/pprof/ -> 404
```

**Proposed (mock):**

```text
Loopback ON   GET /debug/pprof/profile?seconds=30 -> 200, CPU profile
Loopback ON   GET /debug/pprof/heap               -> 200, heap profile
Loopback OFF  GET /debug/pprof/                   -> 404
Paired LAN    GET /debug/pprof/                   -> 404, either switch position
```

Status codes and the 30-second profile duration are lab expectations. Keep the local-control Origin/Host check and agent-token access policy. Use the existing listener, with no extra port or unauthenticated LAN route.

**Measured:** F, desktop Mac baseline: 404 on the loopback index. Lab target: the status matrix above, valid CPU and heap files under loopback ON, zero successful profile requests on LAN and zero when OFF. Verify the local Origin/Host checks and agent-token grants.

**Switch:** Proposed `AO_PPROF=1`, default off, read at startup. A restart with it unset removes the routes.

**Implementation notes:** Explicit standard-library handlers on a private primary handler. Leave the shared `Server.Handler()` router free of profiler routes. See `backend/internal/httpd/server.go:80`, `:129`, `backend/internal/daemon/daemon.go:2063` and `backend/internal/httpd/router.go:622`.

**Open:** None.

## Step 8. End the test run and keep the evidence (AO-718, AO-743)

**Do:** In a lab, use the proposed dev/QA script (script form decided) to start two isolated runs, list them, end one and try selecting the real service. Preview disk cleanup before applying it to the completed run. Rerun the test from the other lab or a fresh registered root.

**Today** — AO-718, laptop ticket. AO-743 requests safe reclaim and a retest.

```text
7 lab services, about 190 processes (laptop)
One ran 3 h 26 min, with 19 chat hosts (laptop)
Two leftover QA roots: 13 GB and 6.8 GB (laptop)
```

desktop Mac scout found 0 matching lab services and no matched roots. Fresh desktop Mac census found 0 other daemon command candidates. The sample does not establish lab disk savings. Today's `ao stop` leaves persistent hosts detached by design.

**Proposed (mock, proposed command names):**

```text
$ scripts/ao-lab.sh start -- "$lab_binary" daemon
Registered isolated lab at <lab>.
$ scripts/ao-lab.sh list
PID    AGE    DATA         PROCESSES
<pid>  <age>  <lab>/data   <count>
<pid>  <age>  <lab>/data   <count>

$ scripts/ao-lab.sh end "$lab"
Lab ended. Owned processes after 15 s: 0 (expected)

$ scripts/ao-lab.sh end <real AO state>
Refusing to end the real service.

$ scripts/ao-lab.sh end "$unregistered"
Refusing to end an unregistered lab.

$ scripts/ao-lab.sh clean --dry-run "$lab"
Would remove: <owned disposable paths>, <bytes>
Keep: <evidence paths>

$ scripts/ao-lab.sh clean "$lab"
Removed: <bytes>. Evidence kept.
```

Refuse aliases of real data, symlink escapes, stale process identities, unregistered roots and running labs for disk cleanup. The other lab stays up. Store kept evidence outside disposable paths before deletion and verify it is still readable. On teardown failure report remaining owned processes and keep the root.

**Measured:** G for process and disk checks. Laptop baseline above. Lab target: both owned labs listed, zero owned processes 15 seconds after ending one, the second lab and real service untouched, and only previewed disposable bytes removed. Record before/after allocated KiB, setup wall time on a matched retest and evidence checksum. Disk reclaim and timing have no measured baseline for the desktop Mac. Dependency sharing is outside this slice.

**Switch:** Proposed explicit invocation of the lab script, with no automatic sweep. Delete requires a separate command after preview. The recorded choice was “A script.”

**Implementation notes:** Register ownership at launch: canonical scratch, data and run paths, process identity with start time, tracked detached hosts and kept evidence. Reuse the isolated group and teardown pattern at `backend/e2e/harness_test.go:137`, `:196`. A process group alone misses detached hosts. A different data path alone gives no authority to stop or remove anything. See `backend/internal/cli/stop.go:142`, `backend/internal/daemon/daemon.go:2409`, `backend/internal/httpd/server.go:245` and `backend/internal/adapters/chatdriver/persistenthost/host.go:553`.

**Open:** None.

## Design constraints

* **Already exists:** Desktop ownership and lifecycle logs, live-run matching and reviewer restore, a slow radar poll, bounded structured log rotation, batch prune and incremental vacuum, a migration copy, host ownership locks and an isolated test harness. Keep the desktop's old-build replacement and regular `ao stop` behavior.
* **Where the mock cannot work as imagined:** The current Git watch cannot detect hand edits. A zero-Git minute is a warmed fast-pass check, and the separate cold pass deliberately does work. Renaming an inherited log file cannot bound it. An unsent reviewer draft cannot be detected by the daemon. Ended-session age alone cannot prove safe event deletion. Same-version log lines and the copy's age cannot prove seven days on the new build. The retention check needs reliable upgrade/rollback evidence, with retention on uncertainty. A rollback performed wholly by a historical binary that does not record build identity may be invisible. An unregistered lab cannot be ended safely from a process list. An installer that skips launchd readiness needs a desktop-side success/failure handoff.
* **Existing wording and switches:** Reuse `daemon_start`, `daemon_replace`, `daemon_spawned`, `daemon_ready`, `daemon listening`, `Claude launch prepared` and the current collision notice. Reviewer stop, archive cleanup and lab script messages are mocks. Worker chat sleep uses `/api/v1/settings/chat-hibernation` and Developer Mode (`frontend/src/renderer/routes/_shell.tsx:1362`), with a source default of 10 minutes (`backend/internal/service/chat/hibernate.go:25`). The reviewer rule is independent of worker chat sleep. The profiling startup switch follows `parseToggleEnv` (`backend/internal/config/config.go:658`).

## Appendix. Measurement recipes

Run these recipes on disposable fixtures. Set `AO_DATA_DIR` and `AO_RUN_FILE` to the lab's data directory and run file under its scratch root. Set `LAB_APP_STATE` to the desktop capture directory in the disposable macOS account or VM. In that account or VM, point `AO_DATA_DIR` at the fixture's data directory for any desktop files you are measuring. Use `LAB_DIR` for the lab scratch root. Capture only new events after each test begins and keep any retained evidence outside paths marked disposable.

**A — Install lifecycle. B — Startup and lab log markers. C — SQLite samples. E — File and directory metadata.** The desktop Mac baseline lifecycle counts were bounded-tail totals. There was no `daemon listening` marker in the final baseline log tails, so those tails cannot measure a fresh startup window. For QA, bound the measurement to the new install or start window and pair start, ready, reviewer launches and delivered notices by time and process. Find the lab-only crash marker with `tail -c 262144 "$LAB_APP_STATE/daemon.log" | grep -F 'startup crash'` and repeat against `daemon.log.1`. The baseline did not include crash injection or the marker check.

For step 2, enable debug logging and put the structured log capture from listen through the next 60 seconds in `LAB_STARTUP_LOG`. Include rotated records if necessary. Set `LAB_LAUNCH_FIXTURES` to a JSON object with the lab review IDs for `settled_reviewer`, `live_reviewer` and `recoverable_reviewer`, and the ordinary lab session ID for `full_history_worker`. The recipe converts each review ID to the logged provider host ID `review-<review ID>` and uses the worker session ID as supplied. Use the structured capture once because the app log can mirror those records. Run the count only when the capture covers the full window within the bounded read. Keep fixture IDs and raw log lines private.

```python
import collections, json, os, pathlib, shlex, sqlite3, time

app_state = pathlib.Path(os.environ["LAB_APP_STATE"]).resolve()
data = pathlib.Path(os.environ["AO_DATA_DIR"]).resolve()
run_root = pathlib.Path(os.environ["AO_RUN_FILE"]).resolve().parent

def tail(path, limit):
    if not path.is_file():
        return []
    with path.open("rb") as f:
        f.seek(max(0, path.stat().st_size - limit))
        return f.read(limit).splitlines()

# A and B: recent lifecycle events and log markers, without printing raw lines.
for name in ("daemon", "desktop"):
    counts = collections.Counter()
    log_root = app_state if name == "desktop" else run_root
    for line in tail(log_root / f"logs/{name}-lifecycle.jsonl", 262144):
        try:
            counts[json.loads(line).get("event")] += 1
        except ValueError:
            pass
    print(name, *(f"{k}={counts[k]}" for k in
        ("daemon_start", "daemon_replace", "daemon_spawned", "daemon_ready")))

for name, path in (("app", app_state / "daemon.log"),
                   ("structured", data / "daemon.log")):
    lines = tail(path, 262144)
    print(name, *(f"{key.decode()}={sum(key in line for line in lines)}" for key in
        (b"daemon listening", b"reviewer chat recovery deferred")))

if startup_log := os.environ.get("LAB_STARTUP_LOG"):
    fixtures = json.loads(os.environ["LAB_LAUNCH_FIXTURES"])
    reviewer_roles = ("settled_reviewer", "live_reviewer", "recoverable_reviewer")
    by_logged_id = {f"review-{fixtures[role]}": role for role in reviewer_roles}
    by_logged_id[fixtures["full_history_worker"]] = "full_history_worker"
    if len(by_logged_id) != 4:
        raise ValueError("Each fixture needs a distinct logged ID")
    launches = collections.Counter()
    for line in tail(pathlib.Path(startup_log), 262144):
        if b"Claude launch prepared" not in line:
            continue
        fields = dict(field.split("=", 1) for field in shlex.split(line.decode()) if "=" in field)
        if fields.get("msg") == "Claude launch prepared" and fields.get("sessionID") in by_logged_id:
            launches[by_logged_id[fields["sessionID"]]] += 1
    print("Claude launch prepared by fixture:", {role: launches[role] for role in by_logged_id.values()})

# C: bounded rowid samples and an indexed open-session read. No payload output.
with sqlite3.connect((data / "ao.db").as_uri()+"?mode=ro",
                     uri=True, timeout=.25) as db:
    deadline = time.monotonic() + 2
    db.set_progress_handler(lambda: time.monotonic() > deadline, 1000)
    print("open sessions (cap 256):", len(db.execute(
        "SELECT 1 FROM sessions WHERE is_terminated=0 LIMIT 256").fetchall()))
    print("recent run states:", dict(collections.Counter(
        state for (state,) in db.execute(
            "SELECT status FROM review_run ORDER BY rowid DESC LIMIT 512"))))
    print("recent payload bytes (sample):", sum(v for (v,) in db.execute(
        "SELECT length(CAST(payload_json AS BLOB)) "
        "FROM conversation_provider_events ORDER BY rowid DESC LIMIT 32")))

# E: file lengths, one directory level, aggregate only.
for directory, names in (
    (app_state, ("daemon.log", "daemon.log.1")),
    (data, ("daemon.log", "daemon.log.1", "ao.db", "ao.db-wal",
            "backups/ao-before-update.db")),
):
    for name in names:
        path = directory / name
        print("app" if directory == app_state else "data", name,
              path.stat().st_size if path.is_file() else "absent")

host_root = data / "chat-hosts"
folders = [p for p in host_root.glob("*") if p.is_dir() and not p.is_symlink()]
print("host folders:", len(folders),
      "with descriptor:", sum((p/"host.json").is_file() for p in folders))
```

For QA repeat C on before/after fixture rows using `WHERE rowid BETWEEN ? AND ? LIMIT 32` in the raw-event query and include `received_at` or the payload-presence field the slice uses. Match the settled review against a known fixture, reading its `created_at`, `started_at`, `ended_at` and `delivered_at`. Use a bounded tail of the lab log to match stop and relaunch to the review. No eligible fixture, stop or retention change was executed here. The fresh desktop Mac SQLite read had 17 open sessions, 346 recent run states and a bounded sample of 32 payload lengths. The desktop Mac baseline also included copy size and mtime and filesystem capacity. For the lab, use `stat -f '%z %m' "$AO_DATA_DIR/backups/ao-before-update.db"` and `df -k "$AO_DATA_DIR"`. The stat confirmed the copy is present and the mtime alone proves no rollback history.

For update-copy QA, use the path from the fixture's `saved a copy of the database before updating it` log entry. Record the size and the count of `expired update database copy removed` entries in the new startup log window. Match the bytes in the expiry log to the eligible fixture's recorded size, confirm that path is absent, and verify the size and presence of the protected and legacy copies. Use the retention fixture's controlled startup clock to cross the cutoff. Changing the copy's mtime does not age its healthy-start record. Restore the protected copy using the troubleshooting procedure in lab scratch, verify chat history and search, and check that the next healthy upgrade starts a new seven-day window. Record cleanup under the fixture owner.

**D — Direct Git children.** The desktop Mac baseline used this 60-second sampler. Polling can miss short-lived children. For QA use the lab's run file and correlate with the proposed pass/worktree counters in the bounded log tail.

```python
import json, os, pathlib, subprocess, time
pid = str(json.loads(pathlib.Path(os.environ["AO_RUN_FILE"]).read_text())["pid"])
seen, git = set(), set()
end = time.monotonic() + 60
while time.monotonic() < end:
    for line in subprocess.check_output(["ps","-axo","pid=,ppid=,comm="], text=True).splitlines():
        f = line.split(None, 2)
        if len(f) == 3 and f[1] == pid:
            seen.add(f[0])
            if os.path.basename(f[2]).strip("()") == "git":
                git.add(f[0])
    time.sleep(.15)
print(f"git={len(git)} direct_children={len(seen)}")
```

**F — Profiling.** The desktop Mac baseline returned 404 on loopback. Use the isolated lab run file and pass the paired lab's `lan_host`, `lan_port` and `lab_token` for the LAN probe. Profile files belong in lab scratch. Discovery did not run the profile commands or the LAN probe.

```sh
port=$(python3 -c 'import json,os,pathlib; print(int(json.loads(pathlib.Path(os.environ["AO_RUN_FILE"]).read_text())["port"]))')
curl --noproxy '*' -sS --max-time 3 -o /dev/null -w '%{http_code}\n' \
  "http://127.0.0.1:$port/debug/pprof/"
# With lab port substituted and the lab switch on:
PPROF_TMPDIR="$LAB_DIR" go tool pprof -top "http://127.0.0.1:$port/debug/pprof/profile?seconds=30"
PPROF_TMPDIR="$LAB_DIR" go tool pprof -top "http://127.0.0.1:$port/debug/pprof/heap"
curl -sS --max-time 3 -o /dev/null -w '%{http_code}\n' \
  -H "Authorization: Bearer $lab_token" "http://$lan_host:$lan_port/debug/pprof/"
```

**G — Lab ownership, reclaim and evidence.** Discovery ran `ps -axo pid=,ppid=,etime=,command=` on the desktop Mac through an aggregate filter. Compared the real run-file PID and counted other command candidates matching an `ao`-prefixed executable followed by `daemon` or `serve --foreground`. The real PID was visible, with zero other candidates. This is a census, not lab enrollment or authority to act. For QA, join this process snapshot to the lab manifest, host descriptors and process start times. `ps -p "$pid" -o lstart=,ppid=,rss=,comm=` checks an enrolled PID without printing command arguments. `du -sk "$lab"` before and after, `shasum -a 256 "$evidence"` before and after, and `/usr/bin/time -p` around the same setup command on both lab builds measure reclaim, evidence integrity and retest cost. Those lab checks have no matching real-service target and were not run here.

Install, restart, edits, review triggers, crash injection, profiling with the switch enabled, authenticated LAN requests, lab teardown and deletion are QA events. None were executed against the real service. No test lab was started for these read-only checks.
