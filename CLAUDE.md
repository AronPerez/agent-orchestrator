# CLAUDE.md

Read and follow [`AGENTS.md`](AGENTS.md) for repository layout, commands, coding conventions, and hard rules.

## App state lives under `~/.ao` only

All app state, the daemon's data dir, `running.json`, worktrees, and the Electron
supervisor's `userData` (Chromium cache, cookies, local/session storage, crash
dumps), must resolve under `~/.ao` (overridable via `AO_DATA_DIR`/`AO_RUN_FILE`).
Never write AO state to `~/Library/Application Support` or any other OS-default
app-data location. The read exceptions are an explicit user-initiated import
from a validated Chrome, Firefox, or Safari profile: read known source files
without modifying them and keep snapshots and results under `~/.ao`; and chat
import reading Conductor's `com.conductor.app/conductor.db` with SQLite
`mode=ro`, never writing or checkpointing it. One
write exception is Chrome mode's native-messaging host manifest, which Chrome
only reads from its own `NativeMessagingHosts` directory: written only by an
explicit `ao browser chrome setup`, removed by `remove`, pointing at a wrapper
under `~/.ao` and holding no AO state. Likewise `ao service install` writes
one launchd/systemd user service file (removed by `ao service uninstall`)
holding only the `ao serve --foreground` command line and environment. The CLI installer
(`scripts/install.sh`) writes one `~/.local/bin/ao` launcher (or
`$AO_INSTALL_BIN_DIR/ao`) that runs `~/.ao/host/current/resources/daemon/ao`
and holds no AO state. On Linux an AppImage (and `ao start` for one) writes
`~/.local/share/applications/agent-orchestrator-ao-app.desktop` and sets it as the
`xdg-mime` default for `ao-app://` and `ao://` (`~/.config/mimeapps.list`): xdg-open
only finds URL handlers there. It holds only `Exec` and `MimeType`, deb/rpm builds
never write it, and the app removes it once the file it names is gone (or delete it).
Session-owned simulators and emulators also live in the platform device folders
(`~/Library/Developer/CoreSimulator/Devices` and `~/.android/avd` by default).
Orchestrator records ownership under `~/.ao`, writes each emulator's configuration
and ownership token in its AVD folder, and deletes only off, unused, unrenamed
devices it made, with simulator logs, 3 days after the session ended and last use.
`frontend/src/main.ts` pins Electron's `userData` to
`~/.ao/electron`; do not remove that override. See the hard rule in `AGENTS.md`.

## Design system

Always read [`DESIGN.md`](DESIGN.md) before making any visual or UI decision.

Read [DESIGN.md](DESIGN.md) and [DESIGN.fork.md](DESIGN.fork.md) together for design guidance and history.
`DESIGN.md` is the current design standard and review guide. Use the approved,
repo-local reference files listed in its "Reference implementation map". Do not
infer a visual rule from another screen just because that screen exists today.
When current code conflicts with the guide, preserve functional behavior and
move the surface toward the guide in the smallest safe change. Build new UI
from shadcn primitives (`components/ui/*`) where a component fits, and log a
targeted migration when an existing mismatch needs broader work.

Text strength, type size, icon size and corner radius are hard rules that CI
checks (`frontend/src/renderer/design-system-guard.test.ts`). The allowed
classes are listed in `AGENTS.md` under "Hard rules and boundaries" and in
`DESIGN.md` under "Hard rules, checked by CI". Existing code is not precedent:
take sizes from those tables, not from a neighbouring component.

When showing or demoing frontend changes, run `ao preview [url]` from inside the
session so the change renders in the desktop browser panel (the inspector rail's
Browser tab); do not just describe it. A new `ao preview` target, `ao browser open`,
or `ao browser tab new` reveals Browser for the session being viewed. Revealing
opens the inspector and selects Browser without changing the routed session,
project, or OS window focus. In a window under 768px a closed inspector stays
closed, since it would cover the chat: its button shows a dot, and opening it
shows Browser. Passive browser activity (`snapshot`, `click`,
`fill`, `errors`, etc.) only badges a hidden Browser tab as unseen. Mention
"check the Browser tab" when passive activity is the only update.
