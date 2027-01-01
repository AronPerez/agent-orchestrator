# AGENTS.md

Operational guidance for coding agents working in this repository. Keep changes small, match the current rewrite architecture, and prefer the documented daemon/API boundaries over behavior from the old TypeScript implementation.

Follow [CONTRIBUTING.md](CONTRIBUTING.md) before choosing an issue or starting work.

Read [DESIGN.md](DESIGN.md) and [DESIGN.fork.md](DESIGN.fork.md) together for design guidance and history.

## Repo layout

- `backend/`: Go rewrite of Agent Orchestrator with the Cobra `ao` CLI, loopback HTTP daemon, services, SQLite storage, lifecycle/reaper, runtime/workspace/agent/tracker adapters, terminal mux, and tests.
- `frontend/`: Electron + React supervisor wired to the daemon through the generated typed client. Treat it as a thin supervisor/UI surface; do not move daemon logic into it.
- `docs/`: Current architecture and status notes. Start here before changing lifecycle, CLI, agents, storage, or daemon behavior.
- `test/`: External smoke/e2e assets, including the CLI fresh-install container check.
- `contracts/cloud/` and `packages/cloud-client/`: the AO Cloud API contract and its typed client. The AO Cloud control plane is not in this repository: it lives in the private `OrchestratorInc/ao-control-plane`, and code here reaches it only through this contract (`scripts/check-public-boundary.sh` enforces it).
- `.github/workflows/`: CI definitions. Mirror these commands locally when possible.

## Commands

From the repo root unless noted:

```bash
npm run lint                         # backend go test ./... + golangci-lint v2.14.0
npm run frontend:typecheck           # frontend TypeScript check
npm run sqlc                         # regenerate backend/internal/storage/sqlite/gen from queries/schema
npm run api                          # regenerate OpenAPI spec + frontend TS types (see API contract changes below)
npx @redwoodjs/agent-ci run --all    # local workflow validation; requires Docker socket
```

Backend-specific checks:

```bash
cd backend
go build ./...
go test ./...
go test -race ./...
go vet ./...
go run ./cmd/ao start
```

Frontend-specific checks:

```bash
cd frontend
npm run typecheck
npm run build
```

When showing or demoing frontend changes, run `ao preview [url]` from inside the session so the change renders in the desktop browser panel (the inspector rail's Browser tab); do not just describe it.

### Desktop lab (running the real Electron app for UI review)

To run, show, or check the desktop app, follow `.agents/skills/ao-desktop-dev/SKILL.md` by default: `npm run dev:warm`, then a launch with per-checkout isolated data and port, ready in about 30 s from a fresh worktree. For visual verification that needs the real app rather than `ao preview` or `dev:web`, run the checkout in an isolated worktree against scratch data. Never use the invoking working tree (it may hold unrelated uncommitted work) and never touch the user's real `~/.ao` data.

```bash
SCRATCH=${AO_SCRATCH_ROOT:-/tmp}         # the machine's one place for scratch work
git worktree add "$SCRATCH/ao-lab" <branch>   # the PR branch under review
cd "$SCRATCH/ao-lab/frontend"
npm run dev:warm                        # real install + predev outputs, cloned from caches when possible (see below)
AO_DATA_DIR="$SCRATCH/ao-lab-data" ./node_modules/.bin/electron-forge start
```

- **Run a real `npm ci`.** Symlinking another checkout's `node_modules` makes React resolve from two physical paths and shares the Vite optimizer cache across checkouts: the symptom is a black window with `Invalid hook call` / `useSyncExternalStore` errors in the renderer console. It also writes `.vite/deps` output into the other checkout's tree.
- **`npm run dev:warm` makes a fresh checkout launchable in seconds.** It never symlinks. When an earlier checkout ran a real `npm ci` with a byte-identical `package-lock.json` (same Node, npm, platform), it clones that install into `frontend/node_modules` (APFS `clonefile` on macOS, `cp --reflink=auto` on Linux; Windows always runs `npm ci`). Otherwise it runs `npm ci` and stores a copy-on-write clone of the result in `~/.ao/warm` (`AO_WARM_DIR`) for the next checkout. An install that does not match `package-lock.json` is not stored. Labs and test homes use a store of their own (`scripts/README.md`). The stored install is captured straight after `npm ci` and never modified, so it holds no `.vite` optimizer cache and no Electron-rebuilt `better-sqlite3`. Each checkout still builds those on its first `electron-forge start`. It then runs the predev steps (below). It writes only git-ignored paths, fails if `git status` changes, and leaves an existing `node_modules` it did not install alone while it still matches `package-lock.json` (`--replace` swaps it anyway). Flags: `--dry-run`, `--worktree <path>`, `--skip-prepare`, `--reuse-daemon <ao binary>`.
- **`predev` (`scripts/dev-prepare.mjs`) caches its outputs by input hash.** The dev daemon, browser extension, wake and dictation helpers, agent-browser runtime and ACP runtime are each keyed by their real inputs: tracked and untracked source files, lockfiles, Go/Swift toolchain and Go env, `VITE_*` env, platform and arch. A step whose output was built from the same key is skipped. A key another checkout already built is cloned from `~/.ao/build-cache/outputs` (`AO_BUILD_CACHE_DIR`). Only new keys build, in parallel. `AO_DEV_BUILD_CACHE=0` runs the original build scripts in order with no cache. Before building, `predev` compares `node_modules` with `package-lock.json` and refreshes it through `dev:warm` when a merge added, bumped or removed a package. A daemon served from the cache reports the commit and date of the build that produced it in `ao version`. `AO_DEV_DAEMON_REUSE=<path to ao>` copies an existing binary instead of building the daemon. It is off by default; use it only when you know the backend is unchanged.
- **Warm every new session automatically.** In the project's Settings → Scripts → Setup, add the step `cd frontend && (npm run dev:warm || echo "dev:warm failed; run npm ci in frontend/")`. Setup steps run in the new worktree, and a failing step blocks the session start, hence the fallback `echo`.
- **Isolate data with `AO_DATA_DIR`.** The lab starts with an empty board; create throwaway sessions inside it to exercise list/detail flows. The Electron `userData` dir already defaults to a dev path, not the production one.
- **Diagnose with `ELECTRON_ENABLE_LOGGING=1`.** Renderer console errors (the cause of most blank windows) land in the launcher's stdout.
- **Killing the forge wrapper is not enough.** The Electron main process cmdline is just `Electron .`, so `pkill -f electron-forge` leaves the app running and the next launch exits silently. Kill the `Electron.app/.../MacOS/Electron` main process explicitly before relaunching.
- A missing-dependency warning for a lazily imported module (for example `mermaid`, which is dynamically imported on first use) does not blank the window; treat it as informational.

## Where to look first

- `README.md`: Current run/config/test quickstart.
- `docs/README.md`: Docs index.
- `docs/documentation-map.md`: Which artifacts are the machine-readable contract layer (`openapi.yaml`, `AGENTS.md`, `skills/`, sqlc `gen/`), what each is source of truth for, and how CI keeps them from drifting.
- `docs/architecture.md`: Backend mental model, package layout, lifecycle/session/service boundaries, and load-bearing rules.
- `docs/STATUS.md`: What is shipped on `main` today and what is still in flight.
- `docs/cli/README.md`: Intended CLI shape, a thin Cobra client over daemon HTTP with no direct storage/runtime access.
- `CLAUDE.md`: Compatibility pointer for Claude Code. It directs agents back to `AGENTS.md`.

For code entry points:

- CLI commands: `backend/internal/cli/*.go`; follow nearby command/test patterns before adding a new style.
- HTTP controllers and DTOs: `backend/internal/httpd/controllers/`.
- Service read/write boundaries: `backend/internal/service/`.
- Domain vocabulary: `backend/internal/domain/`.
- Port contracts: `backend/internal/ports/`.
- SQLite queries/migrations/store: `backend/internal/storage/sqlite/`.
- Generated sqlc code: `backend/internal/storage/sqlite/gen/`.

## Distribution

- The **desktop app** (GitHub Releases) is the canonical, auto-updating install path. Point users there first.
- **npm still works but is no longer recommended.** `0.10.3` is the final version published to npm; the `@aoagents/ao` package is frozen and will not receive further updates. It remains a legacy on-ramp for users who already have `ao` on their PATH, where `ao start` fetches and opens the desktop build. Do not add features, docs, or flows that treat npm as the intended way to install AO.
- **Exactly one publisher.** Only the designated release conductor runs a real publish, on any channel. Divergent artifacts from multiple publishers made the 28-29 Jul macOS incident unreadable. Use the fork dev loop for test builds. Full rule and rationale: `frontend/docs/desktop-release.md`, "Hard rule: exactly one publisher".
- **Verify macOS artifacts with `frontend/scripts/verify-mac-artifact.sh`, never by hand.** It extracts with `ditto -x -k` and runs `codesign --verify --deep --strict`, `spctl -a -vv -t exec`, `xcrun stapler validate`. Plain `unzip` breaks the seal and yields a convincing false failure; `spctl` without `-vv` prints nothing at all on success.
- **macOS ships both a `.zip` and a `.dmg`.** The dmg is first install only. The zip and `latest-mac.yml` must keep publishing forever: electron-updater cannot install an update from a dmg. macOS differential updates are permanently disabled (full download only); see issues #3151 and #3267.

- The desktop typecheck and tests need `npm ci` in **both** `frontend/` and `packages/product-ui/`; the first compiles the second from source.
- Develop CI uses separate workflows with their own path filters (`.github/workflows/`). Check every applicable workflow on the current PR head; this branch has no `ci-ok` aggregate and does not use `scripts/ci-lanes.mjs` to select jobs. A draft or skipped job is not proof the code was tested. Agents should end the turn after opening or updating a PR unless asked to wait or the task requires a result. Start a CI or review watcher only when the user explicitly requests one.

For any change to what the Expo app shows or does, wherever the code is, follow `.agents/skills/mobile-dev/SKILL.md` from the start. If a person could see or feel the difference, test it on iOS and Android with demo data, then show them the screenshots or recordings and wait for their answer before pushing or opening a pull request, including a draft.

For desktop frontend screenshots, GIFs, and renderer visual verification, use the headless web path by default (`npm run web:capture` or `npm run web:preview` in `frontend/` — picks a free port, uses the Rosé Pine dark theme at a fixed viewport, strips `AO_*` env vars, and never touches `~/.ao`). `web:preview` reuses the server already running for this worktree. Stop previews only with `npm run web:preview -- --stop` (or `npm run web:capture -- --stop`), which stops only what this worktree recorded in `frontend/.web-preview/`; never `pkill` or `kill` them by name, since other worktrees run the same command. On Windows, where `--stop` cannot verify ownership, stop it with Ctrl+C in its terminal. Fall back to the full Electron app (`.agents/skills/ao-desktop-dev/SKILL.md`) only when a change needs real Electron, native OS behavior, or a live daemon/PTY (main/preload/IPC, macOS vibrancy or native chrome, `WebContentsView` browser composition, live terminals, mutating daemon/SQLite flows, OS pickers/editor handoff, auto-updater, Cloud OAuth, or native dictation). Never use the user's real `~/.ao` data.

## Coding conventions

- Keep every change surgical and directly tied to the task. Avoid drive-by cleanup, broad renames, formatting churn, speculative abstractions, and architectural refactors unless the task explicitly asks for them.
- Do not add code comments. Use clear names and simple code instead. Add a comment only when it is essential (a constraint or workaround the code cannot show) or a linter or tool requires it (`//go:` directives, sqlc `-- name:`, `// @vitest-environment`), and keep it to one short line.
- Follow existing Go package boundaries. CLI code should call daemon HTTP routes through shared CLI client helpers; it should not open SQLite, spawn runtimes, or call adapters directly.
- Keep Cobra commands in the relevant command file; when a command's tests clear the testing policy keep bar below, table-test them in the style of `backend/internal/cli/*_test.go`.
- Mirror existing response/request DTOs in the CLI instead of importing HTTP controller packages into CLI code, unless the package already establishes that dependency.
- Return usage errors as `usageError` so CLI misuse exits 2; runtime/daemon failures should exit 1. Four other codes exist so an agent can branch on them: 3 for an unknown catalog action (`ao call`), 4 when a grant or an agent token refuses the call, 5 when a waited session asks for an answer, and 124 when a wait times out.
- Preserve API error envelopes and request IDs when surfacing daemon errors.
- Use `context.Context` as the first argument for functions that do I/O or blocking work.
- Do not add abstractions for one-off use cases. Add helpers only when they remove duplication across real call sites.

## Testing policy (fix proof vs. permanent CI tests)

Every change needs proof in the PR. Give the check and result. For UI changes include matched before and after images. That proof does **not** automatically belong in CI forever.

Commit a new permanent CI test (or add cases to an existing suite) only when **both** hold:

1. **Catches a real gap:** It protects against a realistic regression that existing checks (Go compiler, `tsc`, `golangci-lint`, existing unit tests, or E2E suites) do not already catch.
2. **Clears the consequence bar:** The regression would warrant a hotfix or hits a high-consequence area — security/auth/origin boundaries, data loss or corruption (dirty worktrees, SQLite migrations/pragmas, auto-updater), concurrency/races (`-race`), core orchestration/protocol state machines, or a primary user journey.

Default to no permanent tests when verification proof is enough. Either way, report it alongside the proof (`Tests kept: none`, or what the kept tests protect).

- **Do not commit permanent tests for** cosmetic UI/CSS/copy polish, narrow one-off layout tweaks, type-guaranteed invariants, mock-mirror tests that only assert mock call counts, or redundant table rows that exercise the same branch.
- **Avoid one-test file sprawl:** Extend an existing test file when a test clears the keep bar instead of creating a new `*_test.go` or `*.test.ts(x)` file. In Vitest, every file pays environment/setup/import boot overhead; add `// @vitest-environment node` at the top of any pure-logic `.test.ts` file that does not touch the DOM.
- **Prefer real boundaries over heavy mocks:** For multi-step backend flows, prefer real-daemon tests in `backend/e2e/` over wiring fake runtime/workspace/store stubs. Do not add new tests for frozen historical SQLite migrations beyond current-schema and upgrade invariants.
- **CI visibility:** The `changes` job runs `scripts/ci-test-delta.mjs` on PRs to report net test files, lines, and cases so reviewers can apply this keep bar.

## Hard rules and boundaries

- **UI follows `DESIGN.md`. These parts are hard rules, not taste, and CI fails on the first four and on dialog composition** (`frontend/src/renderer/design-system-guard.test.ts`; see `DESIGN.md` "Hard rules, checked by CI"):
  - **Text strength:** only `text-foreground`, `text-muted-foreground` or `text-passive`. Never an opacity step (`text-muted-foreground/60`), and never `opacity-*` on a label or icon; `opacity-*` is for disabled, pending and dragging states only.
  - **Type size:** `text-caption` (11), `text-xs`/`text-label` (12), `text-control` (13), `text-sm`/`text-body` (14); titles `text-subtitle` (16), `text-heading-sm` (18), `text-heading` (22). Never `text-[Npx]`, a half-step, or a new font-size token.
  - **Icon size:** `size-icon-xs` (12), `size-icon-sm` (14, the default for rows, menus and tabs), `size-icon-md` (16, icon buttons and the top bar), `size-icon-lg` (18). Never `size-4`, `h-3 w-3` or `size={16}` on an icon, and never `[&_svg]:size-4`.
  - **Corner radius:** `rounded-xs/sm/md/lg/full` or a named token; every control takes `--radius-control`, and a container's radius is its inner radius plus the gap between them. Never `rounded-[Npx]`.
  - **Dialogs:** every modal is `DialogContent` from `components/ui/dialog`; never a raw Radix dialog. `DialogContent` owns the frame, so pass only size and layout (no `bg-*`, `rounded-*`, `shadow-*`, edge colour); the glass New task dialog and the attachment viewer use `surface="glass"` / `"bare"`. Cancel is `<Button variant="secondary">` and never sits beside a ✕. A confirmation uses `ConfirmDialog`. No raw `<button>` inside a dialog.
  - **Colour:** semantic tokens only (`text-success`, `text-warning`, `text-caution`, `text-destructive`, `text-status-*`). Never a raw palette colour such as `text-orange-300`, in a class or a constant.
  - **Shell gaps** equal the window inset; the gap between the session panel and the inspector is half of it, and no other fraction is allowed.
  - **Build from `components/ui/*`** (`Button`, `Pressable`, the shared menu and select primitives). Do not restyle a control's colour, height, radius or hover through `className`.
  - **Existing code is not precedent.** Do not copy a class from a neighbouring component; take sizes from the tables in `DESIGN.md`. The decisions log at the end of `DESIGN.md` is history and quotes superseded values.
  - **Run `npm run lint:design` in `frontend/` after UI changes and fix what it reports.** Raw colours and classes that generate no CSS fail outright; off-scale values, restyled primitives, inline styles and dynamic classes may not grow in any file (`design-lint-baseline.json`). After fixing findings, lower the baseline with `npm run lint:design -- --update`.
  - **Orchestrator's lint rules (`frontend/oxlint-plugin-ao`) are errors:** no hover or press scale/translate, motion only from the duration and easing tokens, no gradients, no `uppercase`, no raw `<button>` outside `components/ui`, icons only from `@/components/app-icons`, no borrowed `buttonVariants`, and every `oxlint-disable` or `@ts-expect-error` says why after ` -- `. Never add a file to the legacy lists in `.oxlintrc.json`.
  - **When the guard fails, change the class.** Do not add an exception to the guard, invent a token, or respell the literal (`h-[13px] w-[13px]`, an inline `style`) to get past it.
- The daemon's **primary (loopback) listener** stays bound to `127.0.0.1` and unauthenticated. Do not change its bind host or add auth to it. The one exception is opt-in: a caller that presents an agent token (`Authorization: Bearer aoa_...`, set by `AO_TOKEN`) is held to that token's grant by `httpd/access_gate.go`. A caller that presents no token stays unlimited, and no route may come to need a token.
- The daemon MAY run a **second, opt-in LAN listener** (the "Connect Mobile" feature) that binds `0.0.0.0` **only while explicitly enabled**, **only** behind the bearer-password `authMiddleware`, serving the app API but never the loopback-gated control routes (`/shutdown`, internal telemetry control, mobile control). Authenticated `GET /api/v1/telemetry/identity` is an app API route available to a paired phone; it returns the Cloud user ID and GitHub login when present, but no email. **Exactly two routes are exempt from `authMiddleware`.** `GET /api/v1/identity` returns an opaque host id and the mobile contract version so a phone can confirm which machine answered before presenting a credential. See `docs/adr/0003-unauthenticated-identity-probe.md`. That exemption is an exact path, `GET` only, and checked ahead of the lockout. `POST /hooks/{key}` starts a "when called" automation and is checked by that automation's own random key and optional signature; it is one path segment, `POST` only. See `docs/adr/0007-unauthenticated-automation-hook.md`. Any further unauthenticated route needs its own ADR. The direct LAN listener is plaintext for trusted home networks. See `docs/adr/0001-lan-listener-for-mobile.md` and `CONTEXT.md` for the original decision. Current managed cloudflared and Tailscale TLS endpoints wrap this authenticated mobile path; they do not authorize exposing the primary listener or adding an unauthenticated route. See `frontend/src/docs/content/configuration/remote-access.mdx` for current pairing behavior. Do not add any other network-facing bind. Computer use reaches the LAN listener only through the authenticated `/api/v1/remote-computer-use` routes, which accept only a paired device's token and refuse every call until that device's row is on in Settings > Computer use agents > Other computers; the settings themselves stay loopback-only. The authenticated `/api/v1/lend` WebSocket lets another computer's desktop serve this computer's browser and computer-use steps; it refuses agent tokens. See `docs/adr/0009-lend-browser-and-screen.md`.
- Offline exception: `ao triage` reads bounded diagnostics and resolves/launches a coding agent directly so reporting works with the daemon down. It never starts the daemon or opens SQLite.
- The CLI is a thin client. Do not port old in-process TypeScript CLI behavior that bypasses daemon HTTP routes.
- Do not store derived/display session status. Status is derived from durable facts (`activity_state`, `is_terminated`, PR/check/comment facts) at service read time.
- Do not treat failed/unknown runtime probes as proof a session is dead.
- Do not force-delete dirty registered worktrees.
- Do not modify already-merged SQLite migrations. Add a new migration instead.
- Create new SQLite migrations with `npm run migration:create -- <snake_case_name>` (UTC `YYYYMMDDHHMMSSsss` IDs); append the generated ID and filename to `shippedMigrations` in `migrate_burned_versions_test.go`.
- Do not hand-edit `backend/internal/storage/sqlite/gen/*`; change `backend/internal/storage/sqlite/queries/*` or migrations and run `npm run sqlc`.
- SQLite change events come from DB triggers into `change_log`; do not add parallel manual CDC emission from store methods unless the architecture changes explicitly.
- Keep generated OpenAPI/API DTO drift in mind: controller response shapes live in `backend/internal/httpd/controllers/dto.go` and tests may assert CLI/HTTP wire compatibility.
- Do not add network calls to tests unless the package already has an integration/e2e pattern for them. Prefer `httptest`, fakes, and injected dependencies.
- Do not commit local run state, daemon data, temporary worktrees, build outputs, or credentials.

### Writes outside `~/.ao`

The data dir, `running.json`, worktrees and Electron's `userData` (Chromium cache, cookies, storage, crash dumps) must resolve under `~/.ao`, overridable with `AO_DATA_DIR` and `AO_RUN_FILE`. Never use `~/Library/Application Support` or another OS default location for AO state. `frontend/src/main.ts` pins `userData` to `~/.ao/electron`; do not remove that override.

Reads allowed outside `~/.ao`, only when the user starts them:

- **Browser-profile import** reads validated, known source-profile files. It never writes to the source profile, keeps source paths out of the renderer, and puts every snapshot, staging file and result under `~/.ao`.
- **Session import** may read Conductor's `~/Library/Application Support/com.conductor.app/conductor.db`, opened with SQLite `mode=ro` and never written or checkpointed.

Writes allowed outside `~/.ao`. None of them holds AO state:

- **Chrome native-messaging manifest** (`dev.ao.browser_bridge.json`): Chrome finds native hosts only in its own `NativeMessagingHosts` directory (the registry on Windows). Written only by `ao browser chrome setup`, deleted by `remove`, and points at a wrapper under `~/.ao`. The wrapper, endpoint file and unpacked extension stay under `~/.ao`.
- **User service definition**: `ao service install` writes `~/Library/LaunchAgents/dev.agent-orchestrator.serve*.plist` (macOS) or `${XDG_CONFIG_HOME:-~/.config}/systemd/user/agent-orchestrator-serve*.service` (Linux). It holds only the command line and environment of `ao serve --foreground`; `uninstall` removes it.
- **CLI launcher**: `scripts/install.sh` writes `~/.local/bin/ao` (or `$AO_INSTALL_BIN_DIR/ao`), a three-line script that runs `~/.ao/host/current/resources/daemon/ao`. It replaces only its own launcher or a symlink to that exact target (the one `setup-self-hosted.sh` makes), never another `ao`. Delete the file to remove it.
- **Windows CLI launcher**: `scripts/install.ps1` writes `%USERPROFILE%\.local\bin\ao.cmd` (or `$env:AO_INSTALL_BIN_DIR\ao.cmd`), a three-line batch file that runs `~/.ao/host/current/resources/daemon/ao.exe`. It refuses a launcher it did not write. Delete the file to remove it.
- **Windows user PATH**: unless `-NoPath` is given, `scripts/install.ps1` adds that bin folder to the user `Path` value under `HKCU\Environment`, keeping the raw expandable entries, and appends nothing when the folder is already on it. Delete that entry to remove it; the launcher in it can be deleted on its own.
- **Windows service definition**: `ao service install` writes `%LOCALAPPDATA%\ao\service\agent-orchestrator-serve*.xml` with its `.cmd` wrapper and `.pid` file, and registers the Task Scheduler task `\agent-orchestrator-serve*` that runs that wrapper at logon. The files hold only the command line, environment and last PID of `ao serve --foreground`; `uninstall` deletes the files and the task.
- **Linux link handler**: an AppImage writes `${XDG_DATA_HOME:-~/.local/share}/applications/agent-orchestrator-ao-app.desktop` and runs `xdg-mime default` for `x-scheme-handler/ao-app` and `x-scheme-handler/ao`, which records the default in `${XDG_CONFIG_HOME:-~/.config}/mimeapps.list`. xdg-open finds URL handlers only there, and an AppImage installs none.
  - The entry holds only `Exec` (the .AppImage file) and `MimeType`, mode 0644.
  - The packaged AppImage writes it on start when it is missing or different; `ao start` does the same for an AppImage. deb/rpm builds never write it, and neither writer accepts a path holding `%` (GLib would ignore the entry).
  - The app removes it on start once the file it names is gone. Otherwise delete it, or move the default with `xdg-mime default <other>.desktop x-scheme-handler/ao-app`.
- **OpenCode 2 session media**. On resume or export, AO restores missing attachments from the previous private store to OpenCode’s native `opencode/blobs` directory under the session’s data home. Only files referenced by that conversation and matching their content hash are copied. Existing files are left alone.
- **Grok's login lock**: while it reads Grok's plan limits, the daemon holds Grok's own lock, `auth.json.lock` beside Grok's `auth.json` (`~/.grok` by default), and writes its PID and the time there as Grok does, so a refused renewal cannot empty the saved login. It never writes `auth.json`. The daemon creates the lock file if it is missing, as Grok does; it is safe to delete while neither Grok nor the daemon runs.
- **Simulators and emulators made for a session**: `xcrun simctl` and `avdmanager` keep devices only in their own folders, `~/Library/Developer/CoreSimulator/Devices` and the Android AVD folder (`~/.android/avd` by default).
  - `ao device open` makes one there when none is free, or for `--own` and `--model`. In an emulator's folder Orchestrator also sets the name, keyboard and GPU in `config.ini` and writes `orchestrator-made.txt`, a token that proves it made that emulator.
  - The daemon deletes one 3 days after its session ended and it was last used, a simulator with its `~/Library/Logs/CoreSimulator/<udid>`. It deletes only a device recorded in `~/.ao/data/devices/made.json` that is off, unused and not renamed; never one Orchestrator did not make. The user can delete any that is off in Settings › Storage.

A new exception needs a line here in the same PR.

## API contract changes

The daemon API is code-first. The OpenAPI spec and frontend TypeScript types are generated artifacts. Edit the source, then regenerate.

**Source files to edit:**

- `backend/internal/httpd/controllers/dto.go`: request/response shapes.
- `backend/internal/httpd/apispec/specgen/build.go`: operation registry. Add a `schemaNames` entry for any new named type.

**Regenerate after editing:**

```bash
npm run api          # runs api:spec then api:ts in sequence
```

This is equivalent to running:

```bash
npm run api:spec     # cd backend && go generate ./internal/httpd/apispec/...
npm run api:ts       # npx openapi-typescript@7.4.4 backend/internal/httpd/apispec/openapi.yaml -o frontend/src/api/schema.ts
```

**Verify:**

```bash
cd backend && go test ./internal/httpd/...    # spec drift + route/spec parity tests (does not cover schema.ts; the codegen-drift CI job checks it)
```

Commit `openapi.yaml` and `frontend/src/api/schema.ts` together with the Go changes. CI will regenerate both files and fail if the committed versions are out of date. The CLI hand-mirrored DTOs remain a deliberate manual boundary and are not generated.

## PR hygiene

- For every PR, including API submissions, read the [PR description guide](.agents/skills/pr-description/SKILL.md). Give reviewers the decision, trade-off and proof in the first 30 seconds.
- Keep the four headings of `.github/pull_request_template.md` in the PR body, with at most 40 characters under each. Show how the change works in a UML diagram (mermaid `sequenceDiagram`, `stateDiagram-v2`, `classDiagram` or `erDiagram`), which is not counted, or leave it out when there is nothing to draw. Put test results, known gaps and the strongest objection in one PR comment, never in the diagram. When you review a PR, ask for a fix if a diagram names things that are not part of the change, or if its arrows say nothing. The **PR description** check fails a PR into `develop` that breaks this, or a ready screen change without a picture. [CONTRIBUTING.md](CONTRIBUTING.md#the-pr-description-check) has the rules.
- Open PRs as drafts while you are still working on them. CI and AI review feedback on unfinished work mostly tells you things you already know, which clutters your context and spends shared runner time and review budget. Moving a PR to ready is your own call, with no need to ask: do it once you are satisfied the work is complete and outside feedback would tell you something new. If that feedback leads to major rework, the PR can go back to draft.
- Before handing over a PR, run the CI jobs for the areas you touched locally, with the workflow's commands, pinned runtimes and complete suites, not only focused tests. Fix failures and rerun the affected suites, then address remote failures when reported. If a job cannot run locally (another OS, Docker, credentials), say exactly which one and leave verification to CI. Never label it locally passed. Never run publishing or a production deployment as a validation step.
- Branch from `main` unless explicitly continuing an existing PR.
- Keep one issue per PR. If asked for separate work, create a separate branch and PR.
- Use conventional commit messages (`feat:`, `fix:`, `docs:`, `test:`, `chore:`).
- Explain intentional omissions in the PR body, especially when the TypeScript original had more behavior than the Go rewrite domain currently supports.
- Run the narrowest relevant tests first, then the repo/CI commands that match the touched area.
