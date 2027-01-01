# scripts/

## Start, end and clean an isolated QA lab

On macOS, use Python 3 and an executable daemon build from your checkout.

```sh
scripts/ao-lab.sh start -- "$lab_binary" daemon
scripts/ao-lab.sh list
scripts/ao-lab.sh end "$lab_root"
scripts/ao-lab.sh clean --dry-run "$lab_root"
scripts/ao-lab.sh clean "$lab_root"
```

Use the exact canonical root printed by `start`. The lab gets its own home, data
directory, run file and loopback port under the system temp directory, or under
the scratch root if you name one. The registration and log stay in that root
after `end`. Set `AO_LAB_PARENT` to an existing mode-0700 canonical directory
inside `/tmp` or the scratch root to use a separate registry.

### Keep labs on another drive

Set `AO_SCRATCH_ROOT` to one existing folder, for example on a data drive. Labs
then go to `$AO_SCRATCH_ROOT/ao-labs-<uid>`, and `AO_LAB_PARENT` may name a
registry anywhere under that root. Registries under `/tmp` keep working, and
without the setting nothing changes.

- The root and every folder between it and the registry must be yours and not
  writable by other users. The path must not go through a link.
- The root must not overlap `~/.ao`, or a folder that `~/.ao` or `~/.ao/data`
  links to.
- The drive must be local and must not ignore file ownership. External drives
  often do. Turn it off in Finder > Get Info > "Ignore ownership on this volume".
- `start` refuses a registry inside a repository or worktree.
- `start` refuses a registry path longer than 67 bytes. macOS limits a socket
  path to 103 bytes, and the service keeps two sockets in the lab. Two agents
  keep longer ones, which nothing checks: for Prime Agent use at most 47 bytes,
  for Pi at most 53 minus the length of the session ID.

Only the current root counts. To reach labs made before the setting changed,
name the old place for that one command:

```sh
AO_LAB_PARENT="/private/tmp/ao-labs-$(id -u)" scripts/ao-lab.sh list
AO_SCRATCH_ROOT="$old_root" AO_LAB_PARENT="$old_root/ao-labs-$(id -u)" scripts/ao-lab.sh end "$lab_root"
```

If a drive was disconnected while it held labs, `end` and `clean` can refuse
them afterwards, because macOS may give the drive a new device number. Nothing
is deleted. Check that no process uses the lab, then remove its folder yourself.

### Labs share one dependency store

`start` makes the folder `dependencies` beside the labs of a registry and names it
to each lab: finished installs (`AO_WARM_DIR`) and the npm cache in `npm-cache`.
The first `npm run dev:warm` in a lab session downloads, and the next ones copy
that install. Your `~/.ao/warm`, `~/.npm`, `.npmrc` and sign-ins are neither read
nor changed. A registry of its own has a store of its own.

An install that code under test puts there is reused by later labs. Delete the
store before a proof that must not depend on earlier labs.

A test home that you set up yourself can use the same store. Name it before you
change `HOME`:

```sh
store="${AO_LAB_PARENT:-${AO_SCRATCH_ROOT:-/private/tmp}/ao-labs-$(id -u)}/dependencies"
python3 -I scripts/ao-lab-store.py &&
  (umask 077; mkdir -p "$store/npm-cache" "$store/.ao-cache-v2/node_modules") &&
  export AO_WARM_DIR="$store" npm_config_cache="$store/npm-cache"
```

The first command refuses a store that is a link, belongs to somebody else or is
open to other users. It does not check the folders inside. Only `start` does.

Each install takes about 1.3 GB. The store keeps the three that were used last,
and the npm cache starts at about 0.3 GB and only grows. Keep the checkouts on the
same drive, because a copy to another drive takes the full space again. You can
delete the store at any time no install runs. The command below refuses while a
lab runs, but it does not notice an install in a test home outside a lab. It also
refuses for a lab that cannot be verified: check that none of its programs runs,
then move its folder out of the scratch root, and never remove it. `end` and
`clean` never delete the store: whoever ran the QA round does that afterwards.

```sh
python3 -I scripts/ao-lab-store.py           # shows the path and size, deletes nothing
python3 -I scripts/ao-lab-store.py delete    # refused while a lab of this registry runs
```

### What teardown and cleanup check

Teardown checks the registered launch and the identity of owned descendants,
including chat and PTY hosts that start separate process sessions. An
unverified live host is reported and left alone. The process census covers
the launch tree and the host records in the lab. Run the script with a trusted
lab build in a disposable QA environment.

A successful teardown means no identified lab process was left when the last
census ran. Once the owned processes are gone, teardown rechecks any remaining
unattributed candidates over about 10 seconds. Observed lab use or a failed
required check prevents a successful end record. A fully detached process
that drops its lab markers can outlive teardown (AO-801).

Before previewing cleanup, move any QA evidence you need to retain into
`"$lab_root/evidence/"` or a separate directory outside the lab. The preview
lists the disposable contents of `data/`, `home/` and `tmp/`, their total
logical file bytes, and the SHA-256 checksums for the daemon log and files in
`evidence/`. Cleanup keeps the registration, sandbox directories and evidence.

Cleanup requires a successful `end` and a lab started with a script that
registers its lock file. Cleanup rechecks ownership, the previewed inventory
and evidence. With a recorded successful end, cleanup also checks for working
directories and open files under the root and for lab launch markers on
unattributed processes. It reports the number of unattributed processes with
no observed lab use. Processes whose details could not be read may be included
in that count. Without a matching end record, an unattributed process still
blocks cleanup. A changed file or evidence requires a fresh
preview. Cleanup lists Codex's generated apply-patch aliases in the disposable
home and removes only the previewed link entries without following their
targets. Other links and unsupported file types are refused. If removal
is interrupted, inspect the remaining files and `.cleanup-pending` for any
entry moved aside but retained. A lab with that directory requires manual
inspection before either cleanup command can run again.

For a matched retest, record `du -sk "$lab_root"` and the retained evidence
checksum before and after cleanup. Use `/usr/bin/time -p` around the same setup
command in two fresh lab runs.

## Local launchd service wrappers

Source of truth for the local launchd service wrappers. These are **deployed by
copy** to `~/.ao/` — launchd runs the copies, not this checkout. After editing a
script here, re-copy and restart the job (see below).

## Fresh machine

Everything below is reproducible from this repo with one command:

```sh
scripts/dev-setup.sh   # build ao, deploy scripts, generate plists, load jobs
```

Idempotent; never restarts an already-loaded job. Prereqs it checks but does
not install: go, node (nvm), tmux, claude, `cd frontend && npm install`.
Full path — prereqs, project registration, verification, pitfalls:
[`skills/machine-setup/SKILL.md`](../skills/machine-setup/SKILL.md).

| File                     | What it is                                                                                                                                                                        |
| ------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `dev-setup.sh`           | one-shot machine setup: builds + deploys all of the below, generates the plists, loads the jobs                                                                                   |
| `mobile-web-server.sh`   | launchd wrapper for the mobile FE — Expo/Metro on the LAN at `:8081` (serves `packages/mobile`)                                                                                   |
| `ao-svc`                 | `up/down/status` for the env + `mobile-web` jobs; `reload` rebuilds the `ao` CLI and refreshes `~/.ao/bin/ao`                                                                     |
| `daemon-build.sh`        | builds `ao` from `backend/` and installs it on PATH (`~/.local/bin/ao` → `~/.cache/aoagents/.../ao`)                                                                              |
| `install-build.sh`       | refresh Go and frontend dependencies, then install the desktop app on this Mac. Add `--remote` for a self-hosted Mac. |
| `install-desktop-app.sh` | package, sign, install and launch the desktop app on macOS. Installs the self-hosted daemon unless given `--no-daemon`. |
| `bootstrap-fork-host.sh` | one command on a fresh Debian/Ubuntu x64 or arm64 host: builds this fork's daemon from `--ref` (default `develop`) and installs it as a systemd user service through upstream's `setup-self-hosted.sh`; re-run to upgrade; `ssh -t user@box 'bash -s -- --lan' < scripts/bootstrap-fork-host.sh` runs it from your laptop. Its test: `bash scripts/bootstrap-fork-host.test.sh {default|lan-ref|bundle|unsupported}` |

The plists at `~/Library/LaunchAgents/dev.agent-orchestrator.{env,mobile-web}.plist`
are **generated by `dev-setup.sh`** — edit the heredocs there, not the installed files.

**The browser UI is not a service any more.** `lan-web` (a Vite renderer on
`:3000`) and `phone-bridge` (`ao-phone-proxy`, which laundered `Origin` headers
so a browser could reach the loopback daemon) were retired once the daemon began
serving the web UI from its own LAN origin. Enable Settings → Connect Mobile and
open the host:port it shows. `dev-setup.sh` boots out both jobs and deletes their
plists on its next run. This needs a daemon built at or after `2399595db` — an
older one answers a browser navigation with a JSON 401.

**One daemon binary: `~/.ao/host/current/resources/daemon/ao`.**
`install-desktop-app.sh` installs it from the freshly built app
(`setup-self-hosted.sh --app`), which also points `~/.ao/bin/ao` and
`~/.local/bin/ao` at it. The `dev.aoagents.self-hosted` LaunchAgent starts it at
login only (no KeepAlive). The desktop app replaces any daemon it did not start
(per-launch browser-runtime token), so the one-shot `dev.agent-orchestrator.env`
job sets `AO_DAEMON_COMMAND` to that same binary, plus `AO_KEEP_DAEMON=1` so
app-spawned daemons survive app quit. Never give a daemon job KeepAlive: once
the app takes over it would respawn into "daemon already running" forever.

## Deploy after editing a script

```sh
cp -f scripts/{ao-svc,mobile-web-server.sh} ~/.ao/
launchctl kickstart -k "gui/$(id -u)/dev.agent-orchestrator.mobile-web"   # if mobile-web changed
```

## Deploy a new ao CLI (`~/.ao/bin/ao`)

Worker sessions run `~/.ao/bin/ao` (their PATH pins `~/.ao/bin` first), a
**separate copy** from the PATH install. Install it **atomically** (`.new` +
`mv`) — a plain `cp -f` over a _running_ binary corrupts its code signature and
macOS SIGKILLs it (`OS_REASON_CODESIGNING`). `ao-svc reload` does this for you.

The daemon itself is bundled inside the desktop app — to deploy a new daemon,
run `install-desktop-app.sh` (below). Live agents keep their old argv across a
daemon replace; to pick up new flags/config, cycle each session:
`ao session kill <id> && ao session restore <id>`.

## Install a new build on a Mac

Run one command on the target Mac from the checkout you want to install.

```sh
./scripts/install-build.sh            # Desktop only
./scripts/install-build.sh --remote   # Desktop and self-hosted daemon with LAN access
```

Add `--no-launch` to either command to leave the app closed. The script needs Go,
Xcode Command Line Tools, nvm and the Node version in the repo's `.nvmrc`.
It runs `go work use ./backend`, `go work sync` and `go work vendor` at the repo
root, then `nvm use` and `npm ci` in `frontend/`. It builds the current checkout
without pulling changes.

The wrapper calls `install-desktop-app.sh --upgrade-daemon` by default. If the
app launches its daemon from `~/.ao/host`, this upgrades that daemon from the same
build and keeps its access and pairing settings; an old daemon there could not
open a database that a newer one migrated. Other Macs get only the app. With
`--remote`, the desktop installer also runs `setup-self-hosted.sh --app` once
using the newly installed app. This updates the service and CLI from the same
build and enables LAN access. No separate setup command is needed.

During a host-backed upgrade that opens the desktop, the app gets 30 seconds
to take responsibility for starting the daemon. If it does, the installer waits
up to 120 seconds from launch for readiness. Otherwise, the installer asks the
user to check for a macOS prompt and gives the new background service up to 120
seconds to become ready. Progress appears every 10 seconds. The desktop can
take over the ready background service when startup continues.

If startup times out, the installer prints a message and checks for readiness
or safe rollback for up to 15 more seconds. If the upgraded service becomes
ready during that check, it keeps the upgraded release. Otherwise it can wait
up to 15 seconds for a failed background service to exit and up to 30 seconds
for the previous service to become ready. It selects the previous release only
after confirming the upgraded service is gone. If it cannot confirm exit, it
leaves the selected release in place and prints retry guidance. The database
stays in place. The older service can refuse to run if the new release already
migrated the database beyond what the older release supports.

If the exact new LaunchAgent process holds the data directory lock after the
startup wait and readiness check, it gets up to 120 more seconds. Progress
continues every 10 seconds. If it still holds the lock after that wait, the
installer reports that startup is still in progress and exits with a nonzero
status while leaving that service and release selected.

If Orchestrator is already open, the installer asks it to quit and waits up to
10 seconds. If a host-backed upgrade leaves the old desktop open, the installer
selects the staged host release and replaces the installed bundle. The running
app and daemon keep serving the old version, including with `--no-launch`.
Restart the desktop when it offers to restart, or quit it from its menu bar
icon and open it again to finish the update. The most recent staged installation
wins. If the bundle cannot be replaced, the prior release stays selected and
the running service continues.

**Packaging.** The desktop installer switches to Node 24 for `npm run package`
because Electron Forge can hang on Node 26. It re-signs local ad-hoc builds to
avoid launchd error 162. macOS auto-update refuses ad-hoc builds, so rerun the
wrapper to update. To reinstall an existing build without refreshing dependencies,
run `scripts/install-desktop-app.sh --skip-build` and add `--no-daemon` for a
desktop-only install.

Don't mutate the tree mid-run. A running daemon with a _different_
`buildIdentity` (git revision + `-dirty`, reported in `/healthz`) surfaces as a
"different build" error instead of a clean takeover.

**Update feed.** `forge.config.ts` bakes the GitHub repo the app's updater
polls from `AO_RELEASE_REPO`, defaulting to upstream — so a plain
`npm run make` builds a fork app that checks **upstream's** releases. The script
sets `AO_RELEASE_REPO` from this checkout's `origin` remote (an explicit
`AO_RELEASE_REPO=owner/repo` wins; `--print-release-repo` shows what it will
bake). This fork publishes no releases, so the updater stays quiet instead of
offering upstream's app.

**Updating a desktop client over SSH.** Add `--remote` only if that Mac also
hosts sessions for other devices.

```sh
ssh -t user@othermac 'cd ~/dev/agent-orchestrator && git pull --ff-only && ./scripts/install-build.sh'
```

It quits the running app, installs, re-signs, and launches in that Mac's GUI
session. A Mac that is only a browser client needs nothing — the host's daemon
serves the UI.

Full runbook (403 mux gotcha, TCC/Desktop override, session-restore behavior):
`~/.ao/FEREADME.md`. Agent-facing guide: `skills/local-services/SKILL.md`.

`running.json` is daemon run-state (`~/.ao/running.json`), regenerated every
start — gitignored here; never commit a stray copy.
