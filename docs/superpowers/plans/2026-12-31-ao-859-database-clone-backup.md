# Instant pre-update database backup and an honest startup banner — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make AO's pre-update database backup take about a second instead of minutes where the file system can clone, and make the daemon and the app say that a backup is running when it cannot.

**Architecture:** `copyDatabase` gains a fast path: flush the WAL, clone `ao.db` with APFS `clonefile`, verify the source did not change, and fall back to today's SQLite backup API on any doubt. The backup API path steps in chunks and reports progress. The daemon turns those reports into a small `starting.json` beside `running.json`; the Electron app reads it while it shows the slow-start banner.

**Tech Stack:** Go (modernc.org/sqlite v1.54.0, golang.org/x/sys/unix), Electron main + React renderer (TypeScript, vitest).

**Spec:** none. Source is the Context below plus a research result from the planning session (not kept in the repository; its conclusions are restated here).

## Context

On 2026-12-31 an upgrade with pending migrations made the daemon copy the 24.2 GB `ao.db` (on a USB APFS drive) with the SQLite backup API before opening its port: 2m48s, logged only after it finished. The app showed "AO daemon is still starting. Session recovery can take a while." with "No startup output was captured yet", because in keep-daemon mode it captures no daemon output and the copying process was the launchd service's daemon, not the app's child. Measured on the same drive: an APFS clone of the 24 GB backup takes 0.02 s.

Research (SQLite docs, clonefile/FICLONE man pages): a file clone is a valid snapshot only when no transaction is in flight and the WAL is empty; an in-process `open`/`close` of the database file while a connection is open can drop POSIX locks (sqlite.org/howtocorrupt.html §2.2); a fallback is mandatory (EXDEV, ENOTSUP); the backup API exposes `Remaining()`/`PageCount()` for progress.

## Design decisions

- **macOS only for the clone.** `clonefile(2)` is path-based, so it opens no descriptor in our process. Linux `FICLONE` needs an in-process open/close of `ao.db` while our connection is open, and ext4 has no reflink; Linux and Windows keep the backup API (now with progress). Follow-up ticket.
- **Never fail an upgrade because the clone failed.** Any clone-path doubt removes the partial file and uses the backup API.
- **No signature changes to functions existing tests call** (`copyDatabase`, `copyBeforeMigration`, `snapshotBeforeOpeningWriter`, `migrateWithUpdateCopy`, `OpenStore`). Progress travels in the `context.Context`.
- **Out of scope (follow-up ticket):** Linux reflink; cloning on the restore path (`update_restore.go:256`); skipping the managed snapshot when no migration is pending; a banner message for the lock-wait phase; moving raw events out of `ao.db`.

### Design call for you: banner wording (approve or edit when approving this plan)

Title stays "Orchestrator daemon is not ready yet". Message, English only like today's slow-start message:

- With a percentage: `AO is backing up its database before updating: 40% done.`
- Without (clone, or total not known yet): `AO is backing up its database before updating. A large database can take a few minutes.`

## Global Constraints

- Branch from `origin/develop` in a new worktree; PR targets `develop`, opened as draft. Never rebase a pushed branch.
- Go tests on this Mac: never `go test ./...`, never a whole package under `-race`. Every command uses the private-HOME form: `env -i HOME="$(mktemp -d)" PATH="$PATH" TMPDIR="$TMPDIR" GOCACHE=$HOME/Library/Caches/go-build GOMODCACHE=$HOME/go/pkg/mod GOWORK=off go test ...` (written out in full each time; below abbreviated as `GT`). Take the shared test slot lock (memory note `test-slot-lock-and-pr-pictures.md`); at most four test processes.
- sqlite package tests are single-threaded: no `t.Parallel()`.
- Go errors come from `backend/internal/errors`; frontend adds no plain `new Error(`.
- One `npm run typecheck` at a time (typecheck lock, memory note `one-type-check-at-a-time.md`).
- All new state stays under `~/.ao` (`starting.json` sits beside `running.json`).
- Do not edit existing tests; if one fails, stop and ask.
- Commits end with `Co-Authored-By: Claude Fable 5.2 <noreply@anthropic.com>`; run `/simplify` before each code commit.

## Review Focus

1. Backups folder on a different volume than `ao.db` (EXDEV): expect the slow copy with progress, a valid backup. Test in Task 1 (`...FallsBackWhenCloneIsUnsupported`).
2. A crashed predecessor left rows in the WAL and the snapshot connection is read-only (managed update path): expect the copy path and those rows in the backup. Test in Task 1 (`...ThroughAReadOnlyConnectionKeepsWALRows`).
3. The source file changes between checkpoint and clone: expect the clone discarded. Test in Task 1 (`...DiscardsACloneWhenTheSourceChanged`).
4. A killed daemon leaves a stale `starting.json`: the app must not say "backing up" forever. Test in Task 4 (15 s freshness).
5. Old service with new app, or new service with old app: generic message, no error. Test in Task 4 (`withStartupProgress(status, null)`), Task 3 (empty run-file path is a no-op).
6. Backup too large for the disk: existing `TestUpdateDatabaseRefusesMigrationWhenCopyCannotFit` must still pass unchanged (run by name in Task 2).

## File structure

| File | Responsibility |
|---|---|
| `backend/internal/storage/sqlite/database_clone_darwin.go` (new) | `platformCloneDatabaseFile` via `unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)` |
| `backend/internal/storage/sqlite/database_clone_other.go` (new, `!darwin`) | returns `errors.ErrUnsupported` |
| `backend/internal/storage/sqlite/database_copy_progress.go` (new) | `UpdateCopyProgress`, context carrier, throttle |
| `backend/internal/storage/sqlite/database_copy.go` | clone fast path, chunked backup, start log |
| `backend/internal/storage/sqlite/db.go` | `OpenStoreReporting`, `copyProgress` option, context into migrate |
| `backend/internal/storage/sqlite/database_clone_test.go` (new) | all new sqlite tests |
| `backend/internal/daemon/startup_status.go` (+ `_test.go`, new) | write/clear `starting.json` |
| `backend/internal/daemon/store_wiring.go`, `daemon.go` (call site near line 395) | pass the reporter |
| `frontend/src/shared/daemon-startup-status.ts` (+ test) | parse, freshness, message text, `withStartupProgress` |
| `frontend/src/shared/daemon-status.ts` | optional `startup` field |
| `frontend/src/renderer/lib/daemon-failure.ts`, `DaemonFailureBanner.test.tsx` | show the message |
| `frontend/src/main.ts` (near lines 3475–3508) | poll `starting.json` |

---

### Task 0: Tickets, worktree, plan copy

- [ ] File the Linear AO ticket via the Linear connector: workspace "Development Template" `06671427-697d-4709-b807-66457aff904d`, `team: {key: "AO"}`, `state: {name: "Backlog"}`, unassigned; remove label "Feature", add "Bug". Title: "Pre-update database backup blocks startup for minutes on a large database". Body: the Context section, acceptance criteria = Verification section. Check for a duplicate first.
- [ ] File a second AO ticket (same settings, no "Bug") listing the "Out of scope" items.
- [ ] Create the worktree with superpowers:using-git-worktrees: branch `ao-859/database-clone-backup` from `origin/develop`.
- [ ] Copy this plan to `docs/superpowers/plans/2026-12-31-ao-859-database-clone-backup.md` and commit it (`docs: plan for AO-859`).

### Task 1: Clone fast path with safe fallback

**Files:** create `database_clone_darwin.go`, `database_clone_other.go`, `database_copy_progress.go`, `database_clone_test.go`; modify `database_copy.go`.

**Interfaces (produces):**
```go
// database_copy_progress.go
type UpdateCopyProgress struct {
	Method   string // "clone" or "copy"; "" on the first report, before the method is known
	Done     int64  // pages copied; 0 for a clone
	Total    int64  // pages in the source; 0 when unknown
	Finished bool
}
func withUpdateCopyProgress(ctx context.Context, report func(UpdateCopyProgress)) context.Context // nil report returns ctx
func reportUpdateCopy(ctx context.Context, p UpdateCopyProgress)                                  // no-op without a reporter

// database_copy.go
var cloneDatabaseFile = platformCloneDatabaseFile // test seam
// copyDatabaseFrom is copyDatabase with an optional clone source: liveDataDir is the
// data dir whose ao.db db is connected to, or "" to always use the backup API.
func copyDatabaseFrom(ctx context.Context, db *sql.DB, target string, recoverLegacyStage bool, liveDataDir string) (string, error)
// copyDatabase keeps its signature and calls copyDatabaseFrom(..., "").
```

Clone algorithm, inside `copyDatabaseFrom` after the `.partial` name is reserved and its handoff recorded, on the same `conn` the backup would use. Any "no" removes the partial, recreates it empty with `O_CREATE|O_EXCL` mode 0600, logs one `slog.Info("database clone not used; copying instead", "reason", ...)`, and continues to the backup API:

1. `liveDataDir != ""`.
2. `PRAGMA wal_checkpoint(TRUNCATE)` on `conn`; an error or first column `!= 0` is a "no" only through step 3 (do not return the error).
3. `before := updateDatabaseFiles(liveDataDir)`: no `-journal`; `-wal` absent or `Size == 0`.
4. `os.Remove(partial)`, then `cloneDatabaseFile(filepath.Join(liveDataDir, "ao.db"), partial)`; any error is a "no".
5. `after := updateDatabaseFiles(liveDataDir)`: `after[""]` has the same `Inode`, `Size`, `Modified` as `before[""]`; WAL still absent or empty.
6. `os.Chmod(partial, 0o600)`; partial size equals `page_count * page_size` read from `conn`; `snapshotLedger(ctx, partial) == migrationLedgerDigest(ctx, db)`.
7. Report `{Method: "clone", Finished: true}` and join the existing tail (`Sync`, `publishUpdateCopy`, directory sync).

- [ ] **Step 1: Write failing tests** in `database_clone_test.go`. Shared helper `newWALDatabase(t, dir, extraPragmas string) *sql.DB` opens `databaseURI(dir)+pragmas+extraPragmas` with driver `"sqlite"`, `SetMaxOpenConns(1)`, creates `goose_db_version` (one applied row) and table `t(id INTEGER PRIMARY KEY, v BLOB)`. Helper `collect(ctx) (context.Context, *[]UpdateCopyProgress)`. `wantMethod := "copy"; if runtime.GOOS == "darwin" { wantMethod = "clone" }`.
  - `TestCopyDatabaseClonesAQuietWALDatabase`: 200 rows; `copyDatabaseFrom(ctx, db, databaseCopyPath(dir), false, dir)`; assert last report `Method == wantMethod && Finished`; copy mode is `0o600`; no `-wal`/`-shm`/`.partial` beside it; opened with `?mode=ro&immutable=1` it has 200 rows.
  - `TestCopyDatabaseIncludesRowsStillInTheWAL`: `&_pragma=wal_autocheckpoint(0)`, insert 200 rows (WAL non-empty, asserted by `os.Stat`); same call; copy has 200 rows; `Method == wantMethod`.
  - `TestCopyDatabaseThroughAReadOnlyConnectionKeepsWALRows`: writer with `wal_autocheckpoint(0)` stays open holding 200 rows in the WAL; source `db` opened with `readOnlyPragmas`; assert `Method == "copy"` and 200 rows.
  - `TestCopyDatabaseFallsBackWhenCloneIsUnsupported`: table-driven over `unix.ENOTSUP`, `unix.EXDEV`, `errors.ErrUnsupported` assigned to `cloneDatabaseFile` (restore with `t.Cleanup`); assert `Method == "copy"`, 200 rows, no `.partial` left.
  - `TestCopyDatabaseDiscardsACloneWhenTheSourceChanged`: seam runs `platformCloneDatabaseFile` then `os.Chtimes(ao.db, now+1h)`; assert `Method == "copy"`, 200 rows.
  - `TestCopyDatabaseWithoutALiveDirNeverClones`: seam fails the test if called; `copyDatabase(ctx, db, target, false)` succeeds.
- [ ] **Step 2: Run** `GT ./internal/storage/sqlite/ -run '^TestCopyDatabase' -count=1` from `backend/`. Expected: build failure, `copyDatabaseFrom` undefined.
- [ ] **Step 3: Implement** the two clone files, `database_copy_progress.go`, and `copyDatabaseFrom` per the algorithm. Keep the backup API branch as `Step(-1)` for now, reporting `{Method: "copy", Finished: true}` after it.
- [ ] **Step 4: Run** the same command. Expected: PASS. Also `GOOS=linux go vet ./internal/storage/sqlite/` and `GOOS=windows go vet ./internal/storage/sqlite/` from `backend/`: no errors.
- [ ] **Step 5: Commit** `perf(upgrade): clone the database for the pre-update backup on APFS (AO-859)`.

### Task 2: Wire the clone into both snapshot paths, start log, chunked progress

**Files:** modify `database_copy.go`, `db.go`; tests in `database_clone_test.go`.

**Interfaces:**
- Consumes: `copyDatabaseFrom`, `withUpdateCopyProgress`, `reportUpdateCopy`.
- Produces:
```go
// db.go
func (s *HostUpdateStartup) OpenStoreReporting(dataDir string, allowNewerSchema bool, lock *datadirlock.Lock, report func(UpdateCopyProgress)) (*Store, error)
// OpenStore calls it with nil. timestampOpenOptions gains copyProgress func(UpdateCopyProgress).
func migrateWithUpdateCopyContext(ctx context.Context, db *sql.DB, dataDir string, lock *datadirlock.Lock, update *HostUpdateStartup) error
// migrateWithUpdateCopy keeps its signature and passes context.Background().
// database_copy.go
var backupStepPages int32 = 16384            // 64 MB at 4 KiB pages
var copyProgressInterval = time.Second       // minimum gap between progress reports
```
- `copyBeforeMigration` (line 102) calls `copyDatabaseFrom(ctx, db, databaseCopyPath(dataDir), recoverLegacyStage, dataDir)`; just before it: `slog.Info("saving a copy of the database before updating it", "bytes", bytes)` and `reportUpdateCopy(ctx, UpdateCopyProgress{})`. The existing "saved a copy" line gains `"method", method`.
- Backup API branch: loop `backup.Step(backupStepPages)` until done; after each step report `{Method: "copy", Done: PageCount-Remaining, Total: PageCount}` no more often than `copyProgressInterval`, and `slog.Info("database copy progress", "percent", ...)` no more often than every 10 s; final report has `Finished: true`. Check `ctx.Err()` between steps.
- `openWithTimestampOptions` builds one `ctx := withUpdateCopyProgress(context.Background(), opts.copyProgress)` and passes it to `snapshotBeforeOpeningWriter` and `migrateWithUpdateCopyContext`.

- [ ] **Step 1: Write failing tests.**
  - `TestCopyDatabaseReportsProgressWhileCopying`: seam returns `errors.ErrUnsupported`; `backupStepPages = 8`, `copyProgressInterval = 0` (restored in cleanup); 2,000 rows of `randomblob(1024)`; assert at least 3 reports with `Method == "copy"`, `Total > 0`, `Done` non-decreasing, last `Done == Total && Finished`.
  - `TestOpenReportsTheUpdateCopyBeforeMigrating`: `openMigratedDatabaseCopyAt(t, dataDir, artifactVersionsByIDMigration(t)-1, pragmas)` + `seedArtifactVersionsByPath` (existing helpers in `migrate_artifact_versions_by_id_test.go`), close; `(*HostUpdateStartup)(nil).OpenStoreReporting(dataDir, false, nil, report)`; assert first report is the zero value, last is `Finished` with `Method == wantMethod`, exactly one `ao-before-update*.db` exists in `backups/`, and `refuseNewerSchema`-style ledger read shows the migration applied.
  - `TestOpenWithoutPendingMigrationReportsNothing`: open twice; second open's reporter is never called.
- [ ] **Step 2: Run** `GT ./internal/storage/sqlite/ -run '^(TestCopyDatabase|TestOpenReports|TestOpenWithoutPending)' -count=1`. Expected: build failure, `OpenStoreReporting` undefined.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run** the same command: PASS. Then by name: `GT ./internal/storage/sqlite/ -run '^(TestUpdateDatabaseRefusesMigrationWhenCopyCannotFit|TestForkUpgrade)' -count=1`: PASS.
- [ ] **Step 5: Whole package once, no `-race`:** `GT ./internal/storage/sqlite/ -count=1 > <scratchpad>/sqlite-pkg.txt 2>&1`: `ok`. Then the new tests with `-race -run '^(TestCopyDatabase|TestOpenReports|TestOpenWithoutPending)'`: PASS.
- [ ] **Step 6: Commit** `perf(upgrade): report backup progress and say when it starts (AO-859)`.

### Task 3: Daemon writes `starting.json`

**Files:** create `backend/internal/daemon/startup_status.go`, `startup_status_test.go`; modify `store_wiring.go`, the `openStore` call in `daemon.go`.

**Interfaces:**
- Consumes: `sqlite.UpdateCopyProgress`, `(*sqlite.HostUpdateStartup).OpenStoreReporting`.
- Produces: file `<dir of cfg.RunFilePath>/starting.json`, written with `hookutil.AtomicWriteFile(path, data, 0o600)`:
```json
{"pid": 123, "phase": "database_backup", "percent": 40, "updatedAt": "2026-12-31T19:40:37Z"}
```
`percent` is omitted when `Total == 0` (clone or unknown). 
```go
type startupStatus struct{ path string; pid int; now func() time.Time } // path "" disables it
func newStartupStatus(runFilePath string) *startupStatus
func (s *startupStatus) reportCopy(p sqlite.UpdateCopyProgress) // writes; write errors are ignored
func (s *startupStatus) clear()                                 // removes the file only if its pid is ours
```
`openStore` gains a `report func(sqlite.UpdateCopyProgress)` parameter; `daemon.go` passes `status.reportCopy` and calls `status.clear()` right after `openStore` returns, success or failure.

- [ ] **Step 1: Write failing tests** in `startup_status_test.go`: `TestStartupStatusWritesBackupProgress` (`{Method:"copy",Done:40,Total:100}` → file has `phase == "database_backup"`, `percent == 40`, our pid, `updatedAt == now()`); `TestStartupStatusOmitsPercentForAClone` (`Total: 0` → no `percent` key); `TestStartupStatusClearRemovesOnlyItsOwnFile` (file with another pid survives `clear()`); `TestStartupStatusWithoutARunFileDoesNothing` (`newStartupStatus("")`: report and clear create nothing, no panic).
- [ ] **Step 2: Run** `GT ./internal/daemon/ -run '^TestStartupStatus' -count=1`. Expected: build failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same command: PASS; then with `-race`: PASS. Whole package once without `-race`: `GT ./internal/daemon/ -count=1 > <scratchpad>/daemon-pkg.txt 2>&1`; compare any failure against the known local-only list in memory note `local-go-test-on-this-mac.md` before treating it as ours.
- [ ] **Step 5: Commit** `feat(daemon): publish backup progress beside the run file (AO-859)`.

### Task 4: App shows the backup in the slow-start banner

**Files:** modify `frontend/src/shared/daemon-status.ts`, `frontend/src/shared/daemon-startup-status.ts` (+ `.test.ts`), `frontend/src/renderer/lib/daemon-failure.ts`, `frontend/src/renderer/components/DaemonFailureBanner.test.tsx`, `frontend/src/main.ts`.

**Interfaces:**
- Consumes: `starting.json` format from Task 3.
- Produces, in `daemon-status.ts`: `startup?: { phase: "database_backup"; percent: number | null }` on `DaemonStatus`.
- Produces, in `daemon-startup-status.ts`:
```ts
export const STARTUP_PROGRESS_FILE = "starting.json";
export const STARTUP_PROGRESS_FRESH_MS = 15_000;
export type DaemonStartupProgress = NonNullable<DaemonStatus["startup"]>;
export function parseStartupProgress(contents: string, nowMs: number): DaemonStartupProgress | null;
export function withStartupProgress(status: DaemonStatus, progress: DaemonStartupProgress | null): DaemonStatus;
export function startupProgressMessage(progress: DaemonStartupProgress): string;
```
`parseStartupProgress` returns null for malformed JSON, a phase other than `"database_backup"`, a missing or unparseable `updatedAt`, or `nowMs - updatedAt > STARTUP_PROGRESS_FRESH_MS`; `percent` becomes `null` unless it is an integer 0–100. `withStartupProgress` returns the same object when `status` is not a slow-start status or nothing changed; otherwise a copy with `startup` set or removed. `isSlowDaemonStartupStatus` and `message` are unchanged. `startupProgressMessage` returns the approved wording.
- `daemonFailureMessage`: first branch after the two `exitReason` checks: `if (isSlowDaemonStartupStatus(status) && status.startup) return startupProgressMessage(status.startup);`
- `main.ts`: `refreshStartupProgress(handshakePath)` reads `path.join(path.dirname(handshakePath), STARTUP_PROGRESS_FILE)`, applies `withStartupProgress(daemonStatus, parseStartupProgress(contents, Date.now()))` (missing file → `null`), and calls `setDaemonStatus` only when the object changed. Call it once right after the `setDaemonStatus(slowDaemonStartupStatus(...))` in the fallback timer, and from the existing `runFileTimer` tick at most once a second while `isSlowDaemonStartupStatus(daemonStatus)`.

- [ ] **Step 1: Write failing tests.** In `daemon-startup-status.test.ts`: fresh file with `percent: 40` → `{phase:"database_backup", percent:40}`; no `percent` → `percent: null`; `percent: 140` → `null` percent; `updatedAt` 15,001 ms old → `null`; `"{"` → `null`; `phase: "other"` → `null`; `withStartupProgress(slow, p).startup` equals `p`; `withStartupProgress(withStartupProgress(slow, p), p)` is identity; `withStartupProgress(withP, null).startup` is undefined; `withStartupProgress({state:"starting"}, p)` is identity; `startupProgressMessage({phase:"database_backup", percent:40})` is `"AO is backing up its database before updating: 40% done."`; with `percent: null` is `"AO is backing up its database before updating. A large database can take a few minutes."`. In `DaemonFailureBanner.test.tsx`: a slow-start status with `startup: {phase:"database_backup", percent:40}` renders the 40% sentence and not "Session recovery"; without `startup` it still renders "Session recovery can take a while."
- [ ] **Step 2: Run** from `frontend/`: `npx vitest run --config vite.renderer.config.ts src/shared/daemon-startup-status.test.ts src/renderer/components/DaemonFailureBanner.test.tsx`. Expected: FAIL (missing exports).
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run** the same vitest command: PASS. Then `npx vitest run --config vite.renderer.config.ts src/shared/bare-error-ratchet.test.ts src/renderer/lib`: PASS. Then `npm run typecheck` (under the typecheck lock) and `npm run lint:design`: clean.
- [ ] **Step 5: Commit** `feat(desktop): say when startup is waiting on a database backup (AO-859)`.

### Task 5: Lab verification, PR

- [ ] Build the daemon from the branch (`go build -o <scratchpad>/ao ./cmd/ao` from `backend/`; confirm the path with `ls backend/cmd`).
- [ ] **Clone path:** make a lab data dir on an APFS volume (`mktemp -d`), seed a database one migration behind with ~2 GB of rows using a build of `origin/develop~N` or the test helper, then run the new daemon with `env -i HOME=<private> AO_DATA_DIR=<lab> AO_RUN_FILE=<lab>/running.json AO_PORT=<free port>` (memory note `lab-daemon-from-a-worker.md`). Expect in its log: `saving a copy of the database before updating it`, then `saved a copy ... method=clone duration=<under 2s>`; `sqlite3 'file:<copy>?mode=ro&immutable=1' 'pragma quick_check'` prints `ok`. Never point any of this at `~/.ao`.
- [ ] **Copy path + banner:** same seed at ~8 GB, with `<lab>/backups` a symlink to a folder on the internal disk. Start the desktop app against the lab dir with the `ao-desktop-dev` skill. Expect `method=copy`, `database copy progress percent=...` lines, `starting.json` appearing and disappearing, and after 30 s the banner showing the approved sentence with a rising percentage. Take stills; attach them to the AO ticket (QA evidence goes on the ticket).
- [ ] Delete the lab dirs, private HOMEs and the built binary.
- [ ] Push the branch, open a draft PR to `develop` titled `AO-859: clone the pre-update database backup and show backup progress`, body = Context, what changed, test lines with the head SHA, the two limits (macOS-only clone; lock-wait phase still generic), ending with `🤖 Generated with [Claude Code](https://claude.com/claude-code)`. Mark ready only after the hosted checks are read green.

## Verification (acceptance)

- On APFS, a pending-migration start logs `method=clone` and the backup step takes under 2 s for a multi-GB database; the backup passes `quick_check` and contains rows that were only in the WAL.
- Where cloning is refused (other volume, non-APFS, Linux, Windows), the backup still succeeds, the log shows a start line and progress lines, and `starting.json` carries a percentage.
- The app banner names the backup, with a percentage when known, and returns to the generic message when no fresh `starting.json` exists.
- Both touched Go packages pass whole without `-race`; new tests pass with `-race`; frontend vitest, typecheck and design lint are clean.

## Changes during execution

The code differs from the plan above in these places. Each was decided while the plan ran; the pull request carries the reasons.

- **Clone conditions (Tasks 1 and 2).** A clone is tried only on macOS (`cloneSupported`), and only when a full copy would also have fit (free space and the file size limit), so the existing disk-space refusal still applies. A checkpoint is issued only when `ao.db-wal` is not empty, and never through the read-only connection of a managed host update, whose rollback needs the database files untouched.
- **Retry tracking (Task 2).** The checkpoint runs before the source is stamped, so a retry still recognises the copy after a clone.
- **Status file (Task 3).** `openStore` keeps its four parameters and calls `openStoreReporting`. A finished copy removes `starting.json`. The percent stops at 99. The file is written without a sync (`hookutil.AtomicWriteFileNoSync`), and a failed write is logged once.
- **App (Task 4).** The app ignores the file's `pid`, because the daemon that copies is often not the app's own child, and relies on the 15 s freshness window. `DaemonStatus` carries two flat fields, `startupPhase` and `startupPercent`. The poll runs on its own one-second timer in `frontend/src/main/startup-progress-poller.ts`, not inside `startDaemonInner`.
- **Verification (Task 5).** No daemon or desktop app was started. The large-database check ran the daemon's own store open with the status writer from a throwaway test against a 3 GB database. The banner in the real app was not exercised.
