#!/usr/bin/env bash
#
# install-desktop-app.sh — build, sign, and install the AO desktop app locally (macOS).
#
# Why this exists: an Electron app built without an Apple Developer ID (the
# default for a local `npm run package`) gets an ad-hoc signature that
#   1. macOS auto-update (Squirrel/ShipIt) refuses — it can't satisfy the
#      installed app's code requirement, so releases can't self-update; and
#   2. is frequently *broken* for a customized bundle ("code has no resources
#      but signature indicates they must be present"), so `open` dies with
#      launchd error 162.
# So local installs have to be done by hand: build, copy into /Applications,
# deep ad-hoc re-sign, strip the quarantine flag, launch. This wraps that.
#
# It also (by default) installs the app's bundled daemon as THE daemon:
# setup-self-hosted.sh --app copies it into ~/.ao/host/current, restarts the
# dev.aoagents.self-hosted LaunchAgent, and points ~/.ao/bin/ao and
# ~/.local/bin/ao at it. The app attaches to that same-build daemon instead of
# spawning its own copy, so app, daemon and CLI all run one commit. Skip with
# --no-daemon.
#
# Usage:
#   scripts/install-desktop-app.sh [options]
#
# Options:
#   --skip-build     Use the existing build in frontend/out (don't run `npm run package`).
#   --no-daemon      Don't install the daemon into ~/.ao/host (app-only update).
#   --upgrade-daemon Upgrade ~/.ao/host only if the app launches its daemon from
#                    there, keeping its access and pairing settings.
#   --no-launch      Install but don't open the app.
#   --dest DIR       Install directory (default: /Applications).
#   --print-release-repo  Print the GitHub owner/repo the build would bake into
#                    the app's updater, then exit.
#   -h, --help       Show this help.
#
# Notes:
#   * macOS only (needs codesign / xattr / open).
#   * The app's updater polls the GitHub repo baked at build time (AO_RELEASE_REPO;
#     forge defaults to upstream). Unset, this script derives owner/repo from this
#     checkout's origin remote, so a fork build never offers upstream's releases.
#   * If APPLE_SIGNING_IDENTITY is set, `npm run package` already signs with a real
#     identity, so the ad-hoc re-sign is skipped (it would clobber that).
#   * The app and the daemon must be built from the SAME commit for the identity
#     match — this script builds the app and reloads the daemon together, so keep
#     the working tree at the commit you want to run.
set -euo pipefail

# --- options ---------------------------------------------------------------
skip_build=0
reload_daemon=1
upgrade_daemon=0
launch=1
print_release_repo=0
dest="/Applications"

while [ $# -gt 0 ]; do
  case "$1" in
    --skip-build) skip_build=1 ;;
    --no-daemon)  reload_daemon=0 ;;
    --upgrade-daemon) upgrade_daemon=1 ;;
    --no-launch)  launch=0 ;;
    --dest)       dest="${2:?--dest needs a directory}"; shift ;;
    --print-release-repo) print_release_repo=1 ;;
    -h|--help)    sed -n '3,45p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $1 (try --help)" >&2; exit 2 ;;
  esac
  shift
done

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "${script_dir}/.." && pwd)"

# --- update feed -----------------------------------------------------------
# forge.config.ts bakes the updater's GitHub repo from AO_RELEASE_REPO and
# defaults to upstream, so a plain `npm run package` builds an app that polls
# upstream's releases. Derive owner/repo from this checkout's origin remote
# instead; an explicit AO_RELEASE_REPO still wins. Always returns 0: an
# unrecognized remote prints nothing and forge keeps its own default.
release_repo_from_remote() {
  local url="$1" path
  case "$url" in
    git@github.com:*) path="${url#git@github.com:}" ;;
    https://github.com/*|http://github.com/*|ssh://git@github.com/*) path="${url#*github.com/}" ;;
    *) return 0 ;;
  esac
  path="${path%/}"
  path="${path%.git}"
  if [[ "$path" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then printf '%s' "$path"; fi
}
if [ -z "${AO_RELEASE_REPO:-}" ]; then
  AO_RELEASE_REPO="$(release_repo_from_remote "$(git -C "$repo_root" remote get-url origin 2>/dev/null || true)")"
  [ -n "$AO_RELEASE_REPO" ] || echo "warning: could not derive owner/repo from the origin remote; forge will use its default release repo (upstream)." >&2
fi
if [ "$print_release_repo" -eq 1 ]; then printf '%s\n' "$AO_RELEASE_REPO"; exit 0; fi
[ -z "$AO_RELEASE_REPO" ] || export AO_RELEASE_REPO

# --- guards ----------------------------------------------------------------
[ "$(uname -s)" = "Darwin" ] || { echo "error: macOS only (uses codesign/xattr/open)." >&2; exit 1; }

frontend="${repo_root}/frontend"
[ -d "$frontend" ] || { echo "error: no frontend/ under ${repo_root}." >&2; exit 1; }

# electron-forge names its output dir <productName>-darwin-<arch>.
case "$(uname -m)" in
  arm64)  arch="arm64" ;;
  x86_64) arch="x64" ;;
  *) echo "error: unsupported arch $(uname -m)." >&2; exit 1 ;;
esac

log() { printf '\033[1;36m==>\033[0m %s\n' "$*"; }

app_uses_host_daemon() {
  local host_daemon="${AO_HOST_INSTALL_DIR:-$HOME/.ao/host}/current/resources/daemon/ao"
  [[ "$(launchctl getenv AO_DAEMON_COMMAND 2>/dev/null || true)" == *"$host_daemon"* ]] ||
    grep -qF '/.ao/host/current/resources/daemon/ao' "$HOME/Library/LaunchAgents/dev.agent-orchestrator.env.plist" 2>/dev/null
}
if [ "$upgrade_daemon" -eq 1 ] && ! app_uses_host_daemon; then reload_daemon=0; fi

# --- 1. build --------------------------------------------------------------
if [ "$skip_build" -eq 0 ]; then
  # @electron/packager 18's extract-zip@2/yauzl@2 silently stalls unzipping
  # Electron on Node >= 26 (promise never settles), so `package` hangs forever.
  # ponytail: drop this once packager stops using extract-zip.
  node_want=24
  nvm_sh="${NVM_DIR:-$HOME/.nvm}/nvm.sh"
  [ -s "$nvm_sh" ] || nvm_sh="$(brew --prefix nvm 2>/dev/null || true)/nvm.sh"
  if [ -s "$nvm_sh" ]; then
    # shellcheck disable=SC1090
    . "$nvm_sh" --no-use && { nvm use "$node_want" || nvm install "$node_want"; } >/dev/null
  fi
  node_major=$(node -p 'process.versions.node.split(".")[0]')
  if [ "$node_major" -ge 26 ]; then
    echo "error: Node $(node -v) hangs electron-forge package (extract-zip unzip stall)." >&2
    echo "       Use Node $node_want: nvm use $node_want && $0" >&2
    exit 1
  fi
  # `package`, not `make`: this script installs the .app from out/, so the zip
  # and dmg distributables (about 20 s) were built and never used. Its
  # prepackage script builds the same daemon and bundled resources as premake.
  log "Building app + daemon (npm run package; update feed: ${AO_RELEASE_REPO:-forge default})…"
  ( cd "$frontend" && npm run package )
else
  log "Skipping build (--skip-build)."
fi

# --- 2. locate the freshly built .app --------------------------------------
# Newest *.app under frontend/out/<name>-darwin-<arch>/ (not the makers' out/make).
app_src="$(
  find "${frontend}/out" -maxdepth 2 -type d -name '*.app' -path "*-darwin-${arch}/*" 2>/dev/null \
    | while read -r p; do printf '%s\t%s\n' "$(stat -f '%m' "$p")" "$p"; done \
    | sort -rn | head -1 | cut -f2-
)"
[ -n "$app_src" ] && [ -d "$app_src" ] || {
  echo "error: no built .app found under ${frontend}/out for arch ${arch}." >&2
  echo "       run without --skip-build, or check that 'npm run package' succeeded." >&2
  exit 1
}
app_name="$(basename "$app_src")"
app_dest="${dest%/}/${app_name}"
log "Built app: ${app_src}"

# --- 3. quit any running instance ------------------------------------------
# You can't cleanly replace a running .app, so ask it to quit first.
#
# This has to happen BEFORE the daemon reload: an app-owned daemon from the old
# bundle still holds :3001, so a daemon kickstarted while it runs quietly falls
# back to an ephemeral port and publishes that in running.json — leaving anything
# pinned to :3001 (the LAN UI's vite proxy) talking to the stale daemon.
bundle_id="$(/usr/libexec/PlistBuddy -c 'Print CFBundleIdentifier' "$app_src/Contents/Info.plist" 2>/dev/null || true)"
app_process="${app_dest}/Contents/MacOS/"
app_pattern="$(printf '%s' "$app_process" | sed 's/[][\.^$*+?(){}|]/\\&/g')"
if [ -d "$app_process" ]; then
  app_process_dir="$(cd "$app_process" && pwd -P)"
  canonical_pattern="$(printf '%s/' "$app_process_dir" | sed 's/[][\.^$*+?(){}|]/\\&/g')"
  app_pattern="${app_pattern}|${canonical_pattern}"
fi
old_app_pids() {
  local result=0
  pgrep -f "$app_pattern" || result=$?
  [ "$result" -le 1 ]
}
old_app_identity() {
  local pid="$1" expected="$2" executable identity uid started
  identity="$(LC_ALL=C TZ=UTC ps -p "$pid" -o uid= -o lstart=)" || return 1
  read -r uid started <<< "$identity"
  [ "$uid" = "$EUID" ] && [ -n "$started" ] || return 1
  executable="$(python3 - "$pid" <<'PY'
import ctypes, os, sys

libproc = ctypes.CDLL("/usr/lib/libproc.dylib")
path = ctypes.create_string_buffer(4096)
if libproc.proc_pidpath(int(sys.argv[1]), path, len(path)) <= 0:
    sys.exit(1)
print(os.path.realpath(os.fsdecode(path.value)))
PY
  )" || return 1
  [ "$executable" = "$expected" ] || return 1
  printf '%s\n' "$started"
}
old_app_quit_failed() {
  echo 'Choose Quit Orchestrator Completely from the menu bar icon, then retry the install.' >&2
  exit 1
}
wait_for_app_exit() {
  local pids
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    pids="$(old_app_pids)" || return 1
    if [ -z "$pids" ] && { [ -z "$old_started" ] || ! kill -0 "$old_pid" 2>/dev/null; }; then return 0; fi
    sleep 0.5
  done
  pids="$(old_app_pids)" && [ -z "$pids" ] && { [ -z "$old_started" ] || ! kill -0 "$old_pid" 2>/dev/null; }
}
old_pid="$(old_app_pids)" || old_app_quit_failed
if [ -n "$old_pid" ]; then
  [ -n "$bundle_id" ] || old_app_quit_failed
  old_executable="$(/usr/libexec/PlistBuddy -c 'Print CFBundleExecutable' "$app_dest/Contents/Info.plist" 2>/dev/null || true)"
  old_started=""
  if [[ "$old_pid" =~ ^[1-9][0-9]*$ && -n "$old_executable" && "$old_executable" != */* && -n "${app_process_dir:-}" ]]; then
    old_executable="$app_process_dir/$old_executable"
    old_started="$(old_app_identity "$old_pid" "$old_executable")" || old_started=""
  fi
  log "Asking Orchestrator to quit and waiting up to 10 seconds for it to exit…"
  osascript -e 'with timeout of 5 seconds' -e "tell application id \"${bundle_id}\" to quit" -e 'end timeout' >/dev/null 2>&1 || true
  if ! wait_for_app_exit; then
    [ -n "$old_started" ] || old_app_quit_failed
    remaining_pids="$(old_app_pids)" || old_app_quit_failed
    if [ -n "$remaining_pids" ]; then
      [ "$remaining_pids" = "$old_pid" ] &&
        [ "$(old_app_identity "$old_pid" "$old_executable")" = "$old_started" ] || old_app_quit_failed
      kill -TERM "$old_pid" 2>/dev/null || true
    elif kill -0 "$old_pid" 2>/dev/null; then
      old_app_quit_failed
    fi
    log "Waiting up to 5 more seconds for the desktop to exit…"
    wait_for_app_exit || old_app_quit_failed
  fi
fi

# --- 4. stop a daemon the old app left behind ------------------------------
# Under AO_KEEP_DAEMON the old bundle's daemon outlives the app and keeps :3001,
# which would make the host install below refuse to start its own. Sessions
# survive: their pty-hosts are adopted by the next daemon.
old_daemon="${app_dest}/Contents/Resources/daemon/ao"
if [ "$reload_daemon" -eq 1 ] && pgrep -f "${old_daemon} daemon" >/dev/null 2>&1; then
  log "Stopping the old app-bundled daemon…"
  "$old_daemon" stop || { echo "error: could not stop ${old_daemon}." >&2; exit 1; }
fi

# --- 5. install ------------------------------------------------------------
log "Installing to ${app_dest}…"
rm -rf "$app_dest"
# Clone the bundle (APFS clonefile via cp -c): about 0.6 s instead of 2.7 s for
# a 650 MB app, and no extra disk until a file changes. Across volumes, or on a
# filesystem without clones, fall back to a plain copy.
if ! cp -cR "$app_src" "$dest/" 2>/dev/null; then
  rm -rf "$app_dest"
  cp -R "$app_src" "$dest/"
fi

# --- 6. sign ---------------------------------------------------------------
if [ -n "${APPLE_SIGNING_IDENTITY:-}" ]; then
  log "APPLE_SIGNING_IDENTITY set — keeping the real signature from the build."
else
  # Deep ad-hoc re-sign. Fixes the broken default electron-forge ad-hoc signature
  # (Identifier=Electron / stale resource rules) that makes launchd reject the app
  # with error 162. Apple Silicon requires a *valid* signature even for local apps.
  log "Ad-hoc re-signing the bundle (local unsigned build)…"
  codesign --force --deep --sign - "$app_dest"
  codesign --verify --deep "$app_dest" || { echo "error: signature verify failed after re-sign." >&2; exit 1; }
fi

# --- 7. de-quarantine ------------------------------------------------------
# Strip com.apple.quarantine so Gatekeeper doesn't block a locally-built app.
xattr -dr com.apple.quarantine "$app_dest" 2>/dev/null || true

# --- 8. install the daemon into ~/.ao/host --------------------------------
if [ "$reload_daemon" -eq 1 ]; then
  log "Installing the bundled daemon into ~/.ao/host (setup-self-hosted.sh --app)…"
  set -- --app "$app_dest"
  if [ "$upgrade_daemon" -eq 1 ]; then set -- "$@" --upgrade; fi
  if [ "$upgrade_daemon" -eq 1 ] && [ "$launch" -eq 1 ]; then
    set -- "$@" --launch-app
    launch=0
  fi
  "${script_dir}/setup-self-hosted.sh" "$@"
fi

# --- 9. launch -------------------------------------------------------------
if [ "$launch" -eq 1 ]; then
  log "Launching…"
  open "$app_dest"
fi

log "Done: ${app_dest}"
