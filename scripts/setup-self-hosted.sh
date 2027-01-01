#!/usr/bin/env bash
# Install AO's daemon resources from a release (the desktop app, or the Linux
# arm64 host package) or a locally built host bundle.
set -euo pipefail

usage() {
	printf '%s
' 'Usage: setup-self-hosted.sh [--nightly | --bundle PATH | --app PATH] [--tunnel] [--install-only | --upgrade]'
	printf '%s\n' 'Installs Orchestrator under ~/.ao/host, starts a user service, and links it to your Orchestrator account (or prints pairing details).'
	printf '%s\n' 'Downloads stable by default; --nightly downloads the newest published nightly.'
	printf '%s\n' '--app installs the daemon from a locally built Agent Orchestrator.app instead.'
	printf '%s\n' '--upgrade replaces the release of an installed systemd or launchd host and restarts it, keeping its service, access and pairing.'
	printf '%s\n' '--upgrade --app PATH --launch-app lets the macOS app start the upgraded host.'
}

bundle=""
app=""
nightly=false
tunnel=false
install_only=false
upgrade=false
launch_app=false
replace_running_app=""
while (($#)); do
	case "$1" in
		--nightly) nightly=true; shift ;;
		--bundle) bundle="${2:?--bundle needs a path}"; shift 2 ;;
		--app) app="${2:?--app needs a path}"; shift 2 ;;
		--tunnel) tunnel=true; shift ;;
		--install-only) install_only=true; shift ;;
		--upgrade) upgrade=true; shift ;;
		--launch-app) launch_app=true; shift ;;
		--replace-running-app) replace_running_app="${2:?--replace-running-app needs a path}"; shift 2 ;;
		-h|--help) usage; exit 0 ;;
		*) usage >&2; exit 2 ;;
	esac
done
sources=0
"$nightly" && sources=$((sources + 1))
[[ -n "$bundle" ]] && sources=$((sources + 1))
[[ -n "$app" ]] && sources=$((sources + 1))
if ((sources > 1)); then
	printf '%s\n' '--nightly, --bundle and --app cannot be combined.' >&2; exit 2
fi
if "$upgrade" && { "$install_only" || "$tunnel"; }; then
	printf '%s\n' '--upgrade cannot be combined with --install-only or --tunnel.' >&2; exit 2
fi
platform="$(uname -s)"
if "$launch_app" && { [[ "$platform" != Darwin || -z "$app" ]] || ! "$upgrade"; }; then
	printf '%s\n' '--launch-app requires --app and --upgrade on macOS.' >&2; exit 2
fi
if [[ -n "$replace_running_app" ]] && { ! "$upgrade" || [[ "$platform" != Darwin || -z "$app" || ! -d "$replace_running_app" ||
	-L "$replace_running_app" || "${app##*/}" != "${replace_running_app##*/}" || "$app" -ef "$replace_running_app" ]]; }; then
	printf '%s\n' '--replace-running-app needs a staged app and a separate installed app with the same name.' >&2
	exit 2
fi

if [[ "$(id -u)" == 0 ]]; then
	printf '%s\n' 'Run this as the user who will own Orchestrator sessions, not as root.' >&2
	exit 1
fi

host_root="${AO_HOST_INSTALL_DIR:-$HOME/.ao/host}"
umask 077
mkdir -p "$host_root/releases"
command -v python3 >/dev/null || { printf '%s\n' 'python3 is required for host setup.' >&2; exit 1; }

# Python locks Bash's inherited fd; the lock remains while Bash holds fd 9 and
# the kernel releases it after SIGKILL. This also works when piped to bash.
lock_path="$host_root/.install.lock"
if [[ -d "$lock_path" ]]; then
	printf 'Legacy install lock directory at %s; confirm no older setup is running before removing it.\n' "$lock_path" >&2
	exit 1
fi
exec 9>> "$lock_path"
lock_state="$(python3 -c '
import fcntl, os, stat, sys
path = sys.argv[1]
opened = os.fstat(9)
named = os.lstat(path)
if not stat.S_ISREG(opened.st_mode) or not stat.S_ISREG(named.st_mode) or (opened.st_dev, opened.st_ino) != (named.st_dev, named.st_ino) or opened.st_uid != os.geteuid() or opened.st_mode & 0o077:
    print("unsafe")
else:
    try:
        fcntl.flock(9, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        print("held")
    else:
        print("ready")
' "$lock_path")"
case "$lock_state" in
	ready) ;;
	held) printf 'Install lock is held at %s/.install.lock; another setup is running.\n' "$host_root" >&2; exit 1 ;;
	unsafe) printf 'Install lock at %s/.install.lock is not a private file owned by this user.\n' "$host_root" >&2; exit 1 ;;
	*) printf 'Cannot acquire install lock: %s\n' "$lock_state" >&2; exit 1 ;;
esac

stage="$(mktemp -d "$host_root/.setup.XXXXXX")"
app_waiter=""
desktop_rollback_pending=false
desktop_fallback=false
desktop_fallback_started=false
cleanup() {
	if "$desktop_rollback_pending"; then
		recover_desktop_upgrade || true
	fi
	if [[ -n "$app_waiter" ]]; then
		kill "$app_waiter" 2>/dev/null || true
		wait "$app_waiter" 2>/dev/null || true
	fi
	rm -rf "$stage"
	exec 9>&-
}
trap cleanup EXIT

arch="$(uname -m)"
case "$platform:$arch" in
	Darwin:arm64) asset='agent-orchestrator-darwin-arm64.zip' ;;
	Darwin:x86_64) asset='agent-orchestrator-darwin-x64.zip' ;;
	Linux:x86_64) asset='agent-orchestrator-linux-x64.AppImage' ;;
	# No arm64 Linux desktop app: releases carry the headless host package instead.
	Linux:aarch64|Linux:arm64) asset='ao-host-linux-arm64.tar.gz' ;;
	*) printf 'Unsupported host platform: %s/%s\n' "$platform" "$arch" >&2; exit 1 ;;
esac
command -v git >/dev/null || { printf '%s\n' 'git is required for Orchestrator projects and worktrees.' >&2; exit 1; }
service_file="$HOME/.config/systemd/user/ao-self-hosted.service"
[[ "$platform" == Darwin ]] && service_file="$HOME/Library/LaunchAgents/dev.aoagents.self-hosted.plist"
if "$upgrade" && [[ ! -L "$host_root/current" || ! -x "$host_root/run-daemon.sh" || ! -f "$service_file" ]]; then
	printf '%s\n' '--upgrade needs a host installed as a service by this script.' >&2; exit 1
fi

extract_host_package() {
	python3 - "$1" <<'PY'
import posixpath, sys, tarfile
with tarfile.open(sys.argv[1], 'r:gz') as archive:
    for entry in archive:
        name = entry.name
        if (name != 'resources' and not name.startswith('resources/')) or '..' in name.split('/'):
            raise SystemExit(f'Unsafe host bundle path: {name}')
        if entry.issym():
            target = posixpath.normpath(posixpath.join(posixpath.dirname(name), entry.linkname))
            if posixpath.isabs(entry.linkname) or not target.startswith('resources/'):
                raise SystemExit(f'Unsafe host bundle link: {name}')
        elif not (entry.isfile() or entry.isdir()):
            raise SystemExit(f'Unsafe host bundle entry: {name}')
PY
	tar -xzf "$1" -C "$stage"
	resources="$stage/resources"
}

if [[ -n "$app" ]]; then
	resources="$app/Contents/Resources"
	[[ -d "$resources/daemon" ]] || { printf 'No daemon inside app bundle: %s\n' "$app" >&2; exit 1; }
elif [[ -n "$bundle" ]]; then
	[[ -f "$bundle" ]] || { printf 'Bundle not found: %s\n' "$bundle" >&2; exit 1; }
	extract_host_package "$bundle"
else
	command -v curl >/dev/null || { printf '%s\n' 'curl is required.' >&2; exit 1; }
	metadata="$stage/release.json"
	# This fork installs its own releases, never upstream's; AO_RELEASE_REPO
	# (owner/repo) overrides. The fork publishes no nightlies.
	release_repo="${AO_RELEASE_REPO:-AronPerez/agent-orchestrator}"
	[[ "$release_repo" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { printf 'Invalid AO_RELEASE_REPO: %s\n' "$release_repo" >&2; exit 2; }
	release_api="https://api.github.com/repos/$release_repo/releases/latest"
	"$nightly" && release_api="https://api.github.com/repos/$release_repo/releases?per_page=100"
	http_code="$(curl -fsSL --retry 3 --connect-timeout 20 --speed-limit 1024 --speed-time 60 -w '%{http_code}' "$release_api" -o "$metadata")" || {
		curl_status=$?
		if [[ "$http_code" == 404 ]] && ! "$nightly"; then
			printf 'No published stable release visible for %s. Use --bundle PATH or, on macOS, --app "/Applications/Agent Orchestrator.app".\n' "$release_repo" >&2
		fi
		exit "$curl_status"
	}
	asset_info="$(python3 - "$metadata" "$asset" "$nightly" <<'PY'
import json, re, sys
release = json.load(open(sys.argv[1]))
if sys.argv[3] == 'true':
    candidates = [r for r in release if r.get('prerelease') and not r.get('draft')
                  and '-nightly.' in r.get('tag_name', '') and r.get('published_at')]
    if not candidates:
        raise SystemExit('No published nightly release found.')
    release = max(candidates, key=lambda r: r['published_at'])
item = next((a for a in release.get('assets', []) if a['name'] == sys.argv[2]), None)
if not item or not re.fullmatch(r'sha256:[0-9a-f]{64}', item.get('digest') or ''):
    hint = ('; this release predates Linux arm64 support: build from source with'
            ' bootstrap-fork-host.sh --ref develop, or pass --bundle') if sys.argv[2].startswith('ao-host-') else ''
    raise SystemExit(f'No verified release asset: {sys.argv[2]}{hint}')
print(f"Downloading Orchestrator release: {release['tag_name']}", file=sys.stderr)
print(item['browser_download_url'])
print(item['digest'][7:])
PY
)"
	url="${asset_info%%$'\n'*}"
	digest="${asset_info#*$'\n'}"
	archive="$stage/$asset"
	curl -fL --retry 3 --connect-timeout 20 --speed-limit 1024 --speed-time 60 "$url" -o "$archive"
	if command -v shasum >/dev/null; then
		actual="$(shasum -a 256 "$archive" | awk '{print $1}')"
	else
		actual="$(sha256sum "$archive" | awk '{print $1}')"
	fi
	[[ "$actual" == "$digest" ]] || { printf '%s\n' 'Release SHA-256 mismatch.' >&2; exit 1; }
	if [[ "$asset" == *.tar.gz ]]; then
		extract_host_package "$archive"
	else
		if [[ "$platform" == Darwin ]]; then
			ditto -x -k "$archive" "$stage/extracted"
		else
			mkdir "$stage/extracted"
			(cd "$stage/extracted" && chmod +x "$archive" && "$archive" --appimage-extract >/dev/null)
		fi
		mapfile_path="$(find "$stage/extracted" \( -path '*/resources/daemon/ao' -o -path '*/Resources/daemon/ao' \) -type f -print -quit)"
		[[ -n "$mapfile_path" ]] || { printf '%s\n' 'Orchestrator daemon missing from release artifact.' >&2; exit 1; }
		resources="$(dirname "$(dirname "$mapfile_path")")"
	fi
fi

ao="$resources/daemon/ao"
node="$resources/acp-runtime/node/bin/node"
adapter="$resources/acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"
for required in "$ao" "$node" "$adapter"; do
	[[ -f "$required" ]] || { printf 'Incomplete Orchestrator host package: %s\n' "$required" >&2; exit 1; }
done
"$ao" version >/dev/null
if "$ao" remote --help >/dev/null 2>&1; then
	remote_status=(remote)
	pair=(remote pair)
	share=(remote on --lan-only)
	login=(remote on)
elif "$ao" remote-host --help >/dev/null; then
	remote_status=(remote-host status)
	pair=(remote-host pair)
	share=(remote-host enable)
	login=(remote-host link)
else
	printf '%s\n' 'This Orchestrator build predates self-hosted remote support; use --bundle from this PR.' >&2
	exit 1
fi
"$node" --version >/dev/null

state=stopped
if [[ -z "$replace_running_app" ]]; then
	# Do not attach a second service to a daemon owned by another AO installation.
	status="$("$ao" status --json)"
	state="$(printf '%s' "$status" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("state", ""))')"
	if [[ "$state" == ready ]]; then
		current_exe="$(printf '%s' "$status" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("executablePath", ""))')"
		real_root="$(cd "$host_root" 2>/dev/null && pwd -P || printf '%s' "$host_root")"
		[[ "$current_exe" == "$real_root"/* ]] && current_exe="$host_root/${current_exe#"$real_root"/}"
		case "$current_exe" in
			"$host_root"/releases/*/resources/daemon/ao|"$host_root"/current/resources/daemon/ao) ;;
			*) printf 'Another Orchestrator daemon is already running: %s. Stop it before setting up this host.\n' "$current_exe" >&2; exit 1 ;;
		esac
	elif [[ "$state" != stopped && "$state" != stale ]]; then
		printf 'An Orchestrator daemon is already present but not ready (%s); resolve it before host setup.\n' "$state" >&2
		exit 1
	fi
fi

if [[ "$platform" == Linux ]] && ! "$install_only"; then
	command -v systemctl >/dev/null || { printf '%s\n' 'systemd user services are required; use --install-only for another service manager.' >&2; exit 1; }
	systemctl --user show-environment >/dev/null 2>&1 || { printf '%s\n' 'systemd user services are unavailable; use --install-only for another service manager.' >&2; exit 1; }
fi
if [[ -e "$host_root/current" && ! -L "$host_root/current" ]]; then
	printf 'Refusing to replace non-symlink: %s/current\n' "$host_root" >&2
	exit 1
fi
previous_target="$(readlink "$host_root/current" 2>/dev/null || true)"
previous_release="$previous_target"
prune_allowed=true
if [[ "$previous_release" == releases/* && "${previous_release#releases/}" =~ ^[0-9]{14}-[0-9]+$ ]]; then
	previous_release="$host_root/$previous_release"
elif [[ -n "$previous_release" ]]; then
	previous_name="${previous_release#"$host_root"/releases/}"
	[[ "$previous_name" != "$previous_release" && "$previous_name" =~ ^[0-9]{14}-[0-9]+$ ]] || prune_allowed=false
fi
running_release=""
if [[ "$state" == ready ]]; then
	case "$current_exe" in
		"$host_root"/releases/*/resources/daemon/ao) running_release="${current_exe%/resources/daemon/ao}" ;;
		"$host_root"/current/resources/daemon/ao) running_release="$previous_release" ;;
	esac
fi

release="$host_root/releases/$(date +%Y%m%d%H%M%S)-$$"
mkdir -p "$release/resources"
cp -R "$resources/daemon" "$resources/acp-runtime" "$release/resources/"
# Packages up to 0.16 still need the tmux they bring.
[[ ! -d "$resources/tmux" ]] || cp -R "$resources/tmux" "$release/resources/"
prune_old_releases() {
	[[ "$prune_allowed" == true ]] || return 0
	for old in "$host_root"/releases/*; do
		[[ -d "$old" && ! -L "$old" && "${old##*/}" =~ ^[0-9]{14}-[0-9]+$ ]] || continue
		[[ "$old" == "$release" || "$old" == "$previous_release" || "$old" == "$running_release" ]] && continue
		rm -rf -- "$old"
	done
}
printf 'Installed Orchestrator host at %s\n' "$release"

supports_host_update=false
update_lock_unsupported=false
if "$upgrade"; then
	update_help_status=0
	update_help="$("$release/resources/daemon/ao" host-update prepare --help 2>&1)" || update_help_status=$?
	if [[ "$update_help_status" == 0 && "$update_help" == *"--staged"* ]]; then
		supports_host_update=true
		prepare_update=(host-update prepare)
		if [[ -n "$replace_running_app" ]]; then prepare_update+=(--staged); fi
		prepared="$("$release/resources/daemon/ao" "${prepare_update[@]}")"
		case "$prepared" in
			"") ;;
			lock-unsupported) update_lock_unsupported=true ;;
			*) printf '%s\n' 'Could not verify the prepared update. The current release remains selected.' >&2; exit 1 ;;
		esac
	elif [[ "$update_help_status" == 0 && "$update_help" == *"Usage:"* && "$update_help" == *"ao [command]"* ]] ||
		[[ "$update_help_status" == 1 && "$update_help" == *'unknown command "host-update"'* ]]; then
		printf '%s\n' 'This release does not support automatic database recovery.' >&2
	else
		printf '%s\n' 'Could not verify update recovery support. The current release remains selected.' >&2
		exit 1
	fi
fi

restore_failed_database() {
	local restored recovery_error="$stage/prepared-recovery-error"
	local args=(host-update restore --installer)
	if [[ -n "${1:-}" ]]; then args+=(--pid "$1"); fi
	if ! restored="$("$resources/daemon/ao" "${args[@]}" --prepared-release "$release" 2>"$recovery_error")" &&
		! restored="$("$release/resources/daemon/ao" "${args[@]}")"; then
		if [[ -s "$recovery_error" ]]; then printf '%s\n' "$(< "$recovery_error")" >&2; fi
		printf 'Recovery could not be verified. Inspect the selected release at %s/current and the database and backups in %s.\n' \
			"$host_root" "${AO_DATA_DIR:-$HOME/.ao/data}" >&2
		return 1
	fi
	printf '%s' "$restored" | python3 -c 'import json, sys; print(json.load(sys.stdin)["converted_database"])'
}

report_restored_database() {
	if [[ -n "$1" ]]; then
		printf 'Converted database retained at %s. Changes saved during the failed update are absent from the restored data.\n' "$1" >&2
	else
		printf '%s\n' 'The previous release was selected without replacing the database.' >&2
	fi
}

publish_staged_desktop() {
	python3 - "$app" "$replace_running_app" "$host_root/current" "$release" "$stage" <<'PY'
import ctypes, os, signal, sys

bundle, installed, current, release, stage = sys.argv[1:]
rename = ctypes.CDLL(None, use_errno=True).renamex_np
rename.argtypes = (ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint)

previous = os.path.join(stage, "current-previous")
staged = os.path.join(stage, "current-next")
os.symlink(os.readlink(current), previous)
os.symlink(release, staged)
signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGHUP, signal.SIGINT, signal.SIGTERM})
try:
    os.replace(staged, current)
except OSError as error:
    sys.exit("Could not select the staged Orchestrator release: " + error.strerror)

# RENAME_SWAP makes the completed bundle visible only after the release is selected.
if rename(os.fsencode(bundle), os.fsencode(installed), 0x00000002):
    error = os.strerror(ctypes.get_errno())
    try:
        os.replace(previous, current)
    except OSError as rollback_error:
        print("Could not restore the previous release selection: " + rollback_error.strerror, file=sys.stderr)
    sys.exit("Could not replace the installed Orchestrator app: " + error)
PY
}

if [[ -n "$replace_running_app" ]]; then
	if ! publish_staged_desktop; then
		if [[ "$(readlink "$host_root/current" 2>/dev/null || true)" == "$previous_target" ]]; then
			rm -rf -- "$release"
		fi
		exit 1
	fi
	# The live daemon may still use any earlier release across repeated staging.
	exit 0
fi

# Point every `ao` on PATH at the installed daemon so the CLI, worker hooks
# (~/.ao/bin is first on their PATH) and the service never drift apart.
# ~/.ao/bin/ao is AO-owned and always replaced; ~/.local/bin/ao only when it
# is absent or a symlink, so a user's own binary there is left alone.
install_cli_link() {
	[[ -z "${AO_HOST_INSTALL_DIR:-}" ]] || return 0
	local link target="$host_root/current/resources/daemon/ao"
	for link in "$HOME/.ao/bin/ao" "$HOME/.local/bin/ao"; do
		mkdir -p "$(dirname "$link")"
		if [[ "$link" == "$HOME/.ao/bin/ao" || -L "$link" || ! -e "$link" ]]; then
			ln -sfn "$target" "$link"
		else
			printf 'Existing %s left unchanged; use %s directly.\n' "$link" "$target" >&2
		fi
	done
}

if "$install_only"; then
	ln -sfn "$release" "$host_root/current"
	install_cli_link
	prune_old_releases
	printf 'Start with: %s/resources/daemon/ao daemon\n' "$host_root/current"
	exit 0
fi

runner="$host_root/run-daemon.sh"
if ! "$upgrade"; then
# A daemon launched by a service must see the same harness tools as this shell.
# AO_RELEASE_REPO is kept so in-place updates (ao's hostupdate) install from
# the same release repo as this install. The bundled Node comes last, only as a
# fallback for hosts without one: it is a hardened-runtime build that refuses
# native addons signed by another team (rolldown, esbuild), so ahead of the
# user's node it breaks npm builds run in agent sessions.
service_path="$HOME/.local/bin:$HOME/.ao/bin:$PATH:$host_root/current/resources/acp-runtime/node/bin"
printf '#!/usr/bin/env bash\nexport PATH=%q\n' "$service_path" > "$runner"
for name in AO_DATA_DIR AO_RUN_FILE AO_PORT AO_RELEASE_REPO; do
	if [[ -n "${!name-}" ]]; then
		printf 'export %s=%q\n' "$name" "${!name}" >> "$runner"
	fi
done
printf 'exec %q daemon\n' "$host_root/current/resources/daemon/ao" >> "$runner"
chmod 700 "$runner"
fi

# The service manager only stops the daemon it started; one from `ao start` or the
# desktop app would keep running the old binary and satisfy the readiness check.
stop_running_daemon() {
	if ! "$release/resources/daemon/ao" stop; then
		printf '%s\n' 'Could not stop the running AO daemon; stop it and retry.' >&2
		return 1
	fi
}

status_state() {
	python3 -c 'import json,sys; print(json.load(sys.stdin).get("state", ""))'
}
desktop_status() {
	python3 -c '
import subprocess, sys
try:
    sys.exit(subprocess.run([sys.argv[2], "status", "--json"], timeout=min(5, int(sys.argv[1]))).returncode)
except subprocess.TimeoutExpired:
    sys.exit(1)
' "$1" "$2" 9>&-
}
desktop_process_pattern() {
	python3 -c '
import os, sys
def literal(path):
    return "".join("\\" + c if c in r"\.^$|?*+()[]{}" else c for c in path)
def paths(path):
    return "(" + "|".join(literal(p) for p in (os.path.abspath(path), os.path.realpath(path))) + ")"
app, host, fallback, expected = sys.argv[1:]
space = "[ \t]"
end = "(" + space + "|$)"
invocation = space + "+(daemon|serve" + space + "+--foreground)" + end
if expected:
    daemons = [paths(expected), paths(os.path.join(host, "current/resources/daemon/ao"))]
    print("^(" + "|".join(daemons) + ")" + invocation)
else:
    daemons = [
        paths(app) + "/Contents/Resources/daemon/ao",
        paths(host) + "/(current|releases/[^/]+)/resources/daemon/ao",
    ]
    runner = "((/usr/bin/env" + space + "+)?(/[^ \t]*/)?bash" + space + "+)?"
    patterns = ["(" + "|".join(daemons) + ")" + invocation,
                runner + paths(host) + r"/run-daemon\.sh" + end]
    if fallback != "true":
        patterns.append(paths(app) + "/Contents/MacOS/agent-orchestrator" + end)
    print("^(" + "|".join(patterns) + ")")
' "$app" "$host_root" "$desktop_fallback" "${1:-}"
}
desktop_processes_gone() {
	local pattern result=0
	pattern="$(desktop_process_pattern)" || return 1
	pgrep -f "$pattern" >/dev/null 2>&1 || result=$?
	[[ "$result" == 1 ]]
}
desktop_daemon_gone() {
	python3 -c '
import json, os, sys
try:
    status = json.load(sys.stdin)
    if status["state"] == "stopped":
        sys.exit(0)
    if status["state"] == "stale" and type(status["pid"]) is int and status["pid"] > 0:
        os.kill(status["pid"], 0)
except ProcessLookupError:
    sys.exit(0)
except (OSError, ValueError, KeyError, TypeError, OverflowError):
    pass
sys.exit(1)
'
}
status_matches_release() {
	python3 -c '
import json, os, sys
expected, *app_run = sys.argv[1:]
try:
    status = json.load(sys.stdin)
    if status["state"] != "ready" or os.path.realpath(status["executablePath"]) != os.path.realpath(expected):
        sys.exit(1)
    if not app_run:
        sys.exit(0)
    with open(status["runFile"]) as f:
        run = json.load(f)
    sys.exit(not (run["appRunId"] == app_run[0] and run["pid"] == status["pid"] and run["owner"] in ("app", "persistent")))
except (OSError, ValueError, KeyError, TypeError):
    sys.exit(1)
' "$@"
}
# Startup migrations on a large database (a VACUUM can take minutes) keep the
# daemon alive but unready, so wait while the service process is still running
# and roll back early only once it has exited.
service_running() {
	if [[ "$platform" == Linux ]]; then
		systemctl --user is-active --quiet ao-self-hosted.service
	else
		[[ "$(launchctl print "gui/$(id -u)/dev.aoagents.self-hosted" 2>/dev/null)" == *"state = running"* ]]
	fi
}
launch_agent_owns_daemon() {
	local pid
	pid="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["pid"])')" || return 1
	launch_agent_owns_pid "$pid"
}
service_owns_daemon() {
	if [[ "$platform" == Linux ]]; then
		local pid
		pid="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["pid"])')" || return 1
		[[ "$pid" == "$(systemctl --user show -p MainPID --value ao-self-hosted.service)" ]]
	else
		launch_agent_owns_daemon
	fi
}
launch_agent_owns_pid() {
	local pid service field equals service_pid rest
	pid="$1"
	service="$(launchctl print "gui/$(id -u)/dev.aoagents.self-hosted" 2>/dev/null)" || return 1
	while read -r field equals service_pid rest; do
		if [[ "$field" == pid && "$equals" == = ]]; then
			[[ "$pid" == "$service_pid" ]]
			return
		fi
	done <<< "$service"
	return 1
}
candidate_owns_startup_lock() {
	local binary="$release/resources/daemon/ao" status pid pattern pids
	status="$(desktop_status 5 "$resources/daemon/ao")" || return 1
	pid="$(python3 -c '
import fcntl, json, os, stat, sys

try:
    data_dir = json.load(sys.stdin)["dataDir"]
    fd = os.open(os.path.join(data_dir, "daemon.lock"), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as lock:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            sys.exit(1)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            pid = int(lock.readline(32))
            if pid > 1:
                print(pid)
                sys.exit(0)
except (OSError, ValueError, KeyError, TypeError):
    pass
sys.exit(1)
' <<< "$status")" || return 1
	pattern="$(desktop_process_pattern "$binary")" || return 1
	pids="$(pgrep -f "$pattern" 2>/dev/null)" && [[ $'\n'"$pids"$'\n' == *$'\n'"$pid"$'\n'* ]] || return 1
	printf '%s\n' "$pid"
}
desktop_background_owns_startup_lock() {
	local pid
	pid="$(candidate_owns_startup_lock)" || return 1
	launch_agent_owns_pid "$pid"
}
wait_for_desktop_host() {
	local budget="$1" binary="$2" status started deadline remaining progress
	started=$SECONDS
	deadline=$((started + budget))
	progress=$((SECONDS + 10))
	while (( (remaining = deadline - SECONDS) > 0 )); do
		if status="$(desktop_status "$remaining" "$binary")" && status_matches_release "$binary" <<< "$status" &&
			service_owns_daemon <<< "$status"; then
			return 0
		fi
		((SECONDS < deadline)) || break
		if ((SECONDS >= started + 5)) && ! service_running; then break; fi
		if ((SECONDS >= progress)); then
			printf 'Still waiting for the Orchestrator service (%d seconds remaining).\n' "$((deadline - SECONDS))" >&2
			progress=$((SECONDS + 10))
		fi
		sleep 1
	done
	return 1
}
desktop_host_stopped() {
	local gui="$1" budget="${2:-5}" status
	! launchctl print "$gui/dev.aoagents.self-hosted" >/dev/null 2>&1 &&
		desktop_processes_gone &&
		status="$(desktop_status "$budget" "$resources/daemon/ao")" && desktop_daemon_gone <<< "$status"
}
desktop_upgrade_ready() {
	local binary="$release/resources/daemon/ao" status
	status="$(desktop_status "$1" "$binary")" || return 1
	if "$desktop_fallback_started"; then
		status_matches_release "$binary" <<< "$status" && launch_agent_owns_daemon <<< "$status"
	else
		[[ -n "${app_run_id:-}" ]] && status_matches_release "$binary" "$app_run_id" <<< "$status"
	fi
}
select_desktop_release() {
	if [[ "$(readlink "$host_root/current" 2>/dev/null || true)" == "$1" ]]; then return 0; fi
	ln -s "$1" "$stage/current-next" &&
		python3 -c 'import os,sys; os.replace(sys.argv[1], sys.argv[2])' "$stage/current-next" "$host_root/current"
}
start_desktop_background_service() {
	local gui
	gui="gui/$(id -u)"
	desktop_host_stopped "$gui" || return 1
	printf '%s\n' 'Waiting up to 120 seconds for the new background service.' >&2
	desktop_fallback_started=true
	launchctl enable "$gui/dev.aoagents.self-hosted" &&
		launchctl bootstrap "$gui" "$plist" && wait_for_desktop_host 120 "$release/resources/daemon/ao"
}
if [[ "$platform" == Linux ]]; then
	if ! "$upgrade"; then
	unit_dir="$HOME/.config/systemd/user"
	mkdir -p "$unit_dir"
	escaped_runner="${runner//%/%%}"
	escaped_runner="${escaped_runner//\\/\\\\}"
	escaped_runner="${escaped_runner//\"/\\\"}"
	# Intentional KillMode=process: a cgroup kill would stop sessions the next daemon must adopt.
	printf '[Unit]\nDescription=Orchestrator self-hosted daemon\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart="%s"\nKillMode=process\nRestart=on-failure\nRestartSec=3\n\n[Install]\nWantedBy=default.target\n' \
		"$escaped_runner" > "$unit_dir/ao-self-hosted.service"
	systemctl --user daemon-reload
	systemctl --user enable ao-self-hosted.service
	fi
	restore_previous_service() {
		if [[ -z "$previous_target" ]]; then
			if ! systemctl --user disable --now ao-self-hosted.service; then
				printf '%s\n' 'Could not stop and disable the failed Orchestrator service.' >&2
			fi
			rm -f -- "$host_root/current"
			return
		fi
		ln -sfn "$previous_target" "$host_root/current"
		if ! systemctl --user restart ao-self-hosted.service; then
			printf 'Previous Orchestrator release restored at %s/current, but its service did not restart.\n' "$host_root" >&2
		fi
	}
	systemctl --user stop ao-self-hosted.service || true
	if ! stop_running_daemon; then
		restore_previous_service
		exit 1
	fi
	ln -sfn "$release" "$host_root/current"
	if ! systemctl --user restart ao-self-hosted.service; then
		if ! "$upgrade"; then
			restore_previous_service
			exit 1
		fi
		printf '%s\n' 'Orchestrator service restart failed; checking the exact candidate before recovery.' >&2
	fi
	if command -v loginctl >/dev/null && [[ "$(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null || true)" != yes ]]; then
		printf 'To keep Orchestrator running after logout: sudo loginctl enable-linger %s\n' "$(id -un)" >&2
	fi
else
	plist="$HOME/Library/LaunchAgents/dev.aoagents.self-hosted.plist"
	mkdir -p "$(dirname "$plist")" "$host_root/logs"
	# With --app the desktop app replaces any daemon it did not start (per-launch
	# browser token), so KeepAlive would respawn into "already running" forever.
	# Start at login only, and have the app spawn this same binary.
	# Otherwise restart only after a crash, so `ao stop` (clean exit) sticks.
	keep_alive=true
	if [[ -n "$app" ]]; then
		keep_alive=false
		launchctl setenv AO_DAEMON_COMMAND "exec $(printf '%q' "$host_root/current/resources/daemon/ao") daemon"
	fi
	if ! "$upgrade"; then
	AO_HOST_PLIST="$plist" AO_HOST_RUNNER="$runner" AO_HOST_LOG_DIR="$host_root/logs" AO_HOST_KEEP_ALIVE="$keep_alive" python3 - <<'PY'
import os, plistlib
data = {
    'Label': 'dev.aoagents.self-hosted',
    'ProgramArguments': [os.environ['AO_HOST_RUNNER']],
    'RunAtLoad': True,
    'KeepAlive': {'SuccessfulExit': False} if os.environ['AO_HOST_KEEP_ALIVE'] == 'true' else False,
    'StandardOutPath': os.path.join(os.environ['AO_HOST_LOG_DIR'], 'daemon.log'),
    'StandardErrorPath': os.path.join(os.environ['AO_HOST_LOG_DIR'], 'daemon.err'),
}
with open(os.environ['AO_HOST_PLIST'], 'wb') as f:
    plistlib.dump(data, f)
PY
	fi
	restore_previous_launch_agent() {
		launchctl bootout "gui/$(id -u)" "$plist" >/dev/null 2>&1 || true
		if [[ -z "$previous_target" ]]; then
			rm -f -- "$host_root/current" "$plist"
			return
		fi
		ln -sfn "$previous_target" "$host_root/current"
		if ! launchctl bootstrap "gui/$(id -u)" "$plist"; then
			printf 'Previous Orchestrator release restored at %s/current, but its LaunchAgent did not start.\n' "$host_root" >&2
		fi
	}
	recover_desktop_upgrade() {
		local gui stopped=false deadline remaining failed_pid=""
		gui="gui/$(id -u)"
		if ! "$desktop_fallback" && ln -s launch-agent "$stage/daemon-starter" 2>/dev/null; then
			desktop_fallback=true
		fi
		printf '%s\n' 'Checking for readiness or a safe rollback for up to 15 more seconds.' >&2
		deadline=$((SECONDS + 15))
		while (( (remaining = deadline - SECONDS) > 0 )); do
			if desktop_upgrade_ready "$remaining"; then
				printf '%s\n' 'The upgraded Orchestrator service is ready. Keeping the new release.' >&2
				return 0
			fi
			remaining=$((deadline - SECONDS))
			((remaining > 0)) || break
			if ! "$desktop_fallback_started" && [[ -f "$stage/daemon-failed" ]]; then
				failed_pid="$(< "$stage/daemon-failed")"
				if [[ "$failed_pid" =~ ^[1-9][0-9]+$ ]]; then
					stopped=true
					break
				fi
				failed_pid=""
			fi
			if { "$desktop_fallback" || [[ -z "$app_waiter" ]] || ! kill -0 "$app_waiter" 2>/dev/null; } &&
				desktop_host_stopped "$gui" "$remaining"; then
				stopped=true
				break
			fi
			((SECONDS < deadline)) || break
			sleep 1
		done
		if ! "$stopped" && "$desktop_fallback_started"; then
			if desktop_background_owns_startup_lock; then
				if [[ "${1:-}" == wait ]]; then
					printf '%s\n' 'The new background service still owns the data directory. Waiting up to 120 more seconds for startup.' >&2
					if wait_for_desktop_host 120 "$release/resources/daemon/ao" || desktop_upgrade_ready 5; then
						printf '%s\n' 'The upgraded Orchestrator service is ready. Keeping the new release.' >&2
						return 0
					fi
				fi
				if desktop_background_owns_startup_lock; then
					printf '%s\n' 'The upgraded service is still starting. Leaving it in place while it holds the data directory lock.' >&2
					return 1
				fi
			fi
			printf '%s\n' 'Stopping the failed background service. Waiting up to 15 seconds for it to exit.' >&2
			launchctl bootout "$gui" "$plist" >/dev/null 2>&1 || true
			deadline=$((SECONDS + 15))
			while (( (remaining = deadline - SECONDS) > 0 )); do
				if desktop_host_stopped "$gui" "$remaining"; then
					stopped=true
					break
				fi
				((SECONDS < deadline)) || break
				sleep 1
			done
		fi
		if ! "$stopped"; then
			if candidate_owns_startup_lock >/dev/null; then
				printf '%s\n' 'The upgraded service is still starting and owns the data directory. Leaving it in place.' >&2
				return 1
			fi
			printf '%s\n' 'Could not confirm service exit. Leaving the selected release in place to avoid starting a second service.' >&2
			printf '%s\n' 'If Orchestrator remains unavailable, quit the app completely and inspect the service logs before retrying.' >&2
			return 1
		fi
		desktop_fallback_started=false
		local converted
		if "$supports_host_update"; then
			converted="$(restore_failed_database "$failed_pid")" || return 1
			report_restored_database "$converted"
		else
			select_desktop_release "$previous_target" || return 1
			report_restored_database ""
		fi
		printf '%s\n' 'Starting the previous Orchestrator service and waiting up to 30 seconds for readiness.' >&2
		if launchctl enable "$gui/dev.aoagents.self-hosted" &&
			launchctl bootstrap "$gui" "$plist" && wait_for_desktop_host 30 "$host_root/current/resources/daemon/ao"; then
			printf '%s\n' 'The previous Orchestrator service is ready.' >&2
			return 1
		fi
		printf '%s\n' 'Restored the previous host release, but its LaunchAgent did not become ready. Inspect the service logs.' >&2
		return 1
	}
	launchctl bootout "gui/$(id -u)" "$plist" >/dev/null 2>&1 || true
	# A disabled label (e.g. toggled off in Login Items) makes bootstrap fail with EIO.
	if ! "$launch_app"; then
		launchctl enable "gui/$(id -u)/dev.aoagents.self-hosted"
	elif launchctl print "gui/$(id -u)/dev.aoagents.self-hosted" >/dev/null 2>&1; then
		printf '%s\n' 'Could not unload the previous Orchestrator LaunchAgent.' >&2
		exit 1
	fi
	if "$launch_app" && ! "$update_lock_unsupported"; then
		desktop_rollback_pending=true
		trap 'exit 130' INT
		trap 'exit 143' TERM
	fi
	if ! stop_running_daemon; then
		if ! "$launch_app"; then restore_previous_launch_agent; fi
		exit 1
	fi
	if "$launch_app" && ! desktop_processes_gone; then
		printf '%s\n' 'Could not confirm that the previous service has exited safely.' >&2
		exit 1
	fi
	if "$launch_app"; then
		select_desktop_release "$release"
	else
		ln -sfn "$release" "$host_root/current"
	fi
	if "$launch_app"; then
		app_run_id="apprun-$(python3 -c 'import uuid; print(uuid.uuid4())')"
		app_env=(--env "AO_APP_RUN_ID=$app_run_id" --env AO_KEEP_DAEMON=1
			--env "AO_DESKTOP_INSTALL_HANDOFF=$stage" --env "AO_DESKTOP_INSTALL_RELEASE=$release"
			--env "AO_DAEMON_COMMAND=exec $(printf '%q' "$release/resources/daemon/ao") daemon")
		for name in AO_DATA_DIR AO_RUN_FILE AO_PORT; do
			if [[ -n "${!name-}" ]]; then app_env+=(--env "${name}=${!name}"); fi
		done
		printf '%s\n' 'Launching Orchestrator. Waiting up to 30 seconds for the desktop to start its service.' >&2
		open -W "${app_env[@]}" "$app" 9>&- &
		app_waiter=$!
		desktop_fallback_at=$((SECONDS + 30))
		desktop_fallback_checked=false
		desktop_deadline=$((SECONDS + 120))
		desktop_progress=$((SECONDS + 10))
	elif ! launchctl bootstrap "gui/$(id -u)" "$plist"; then
		if ! "$upgrade"; then
			restore_previous_launch_agent
			exit 1
		fi
		printf '%s\n' 'Orchestrator LaunchAgent start failed; checking the exact candidate before recovery.' >&2
	fi
fi

ready=false
for ((attempt = 1; attempt <= 900; attempt++)); do
	if "$launch_app"; then
		(( (remaining = desktop_deadline - SECONDS) > 0 )) || break
		if desktop_upgrade_ready "$remaining"; then
			ready=true
			break
		fi
		[[ ! -f "$stage/daemon-failed" ]] || break
		if ! "$desktop_fallback_checked" && { ((SECONDS >= desktop_fallback_at)) || ! kill -0 "$app_waiter" 2>/dev/null; }; then
			desktop_fallback_checked=true
			if ln -s launch-agent "$stage/daemon-starter" 2>/dev/null; then
				desktop_fallback=true
				printf '%s\n' 'Check for a macOS prompt while Orchestrator starts the background service.' >&2
				if start_desktop_background_service; then ready=true; fi
				break
			fi
		fi
		kill -0 "$app_waiter" 2>/dev/null || break
		((SECONDS < desktop_deadline)) || break
		if ((SECONDS >= desktop_progress)); then
			if "$desktop_fallback_checked"; then
				printf 'Still waiting for the desktop daemon (%d seconds remaining).\n' "$((desktop_deadline - SECONDS))" >&2
			else
				printf 'Still waiting for the desktop (%d seconds before starting the background service).\n' "$((desktop_fallback_at - SECONDS))" >&2
			fi
			desktop_progress=$((SECONDS + 10))
		fi
	else
		if status="$("$resources/daemon/ao" status --json)" && state="$(status_state <<< "$status")" &&
			[[ "$state" == ready ]] && { ! "$upgrade" || status_matches_release "$release/resources/daemon/ao" <<< "$status"; }; then
			ready=true
			break
		fi
		# Give the service manager a few seconds to spawn the process before trusting "not running".
		if ((attempt > 5)) && ! service_running; then
			break
		fi
	fi
	if ! "$launch_app" && ((attempt == 20)); then
		printf '%s\n' 'AO is still starting (database migrations can take several minutes); waiting.' >&2
	fi
	sleep 1
done
if ! "$ready"; then
	if "$update_lock_unsupported"; then
		printf '%s\n' 'The upgraded Orchestrator service did not become ready. Automatic recovery is unavailable because the data folder does not support file locking. The upgraded release remains selected. Inspect the service logs.' >&2
		exit 1
	fi
	if "$launch_app"; then
		printf '%s\n' 'The upgraded Orchestrator service did not become ready within the startup wait.' >&2
		if ! recover_desktop_upgrade wait; then
			desktop_rollback_pending=false
			exit 1
		fi
	else
		if ! "$upgrade"; then
			if [[ "$platform" == Linux ]]; then
				restore_previous_service
			else
				restore_previous_launch_agent
			fi
		elif ! service_running && ! candidate_owns_startup_lock >/dev/null; then
			if ! "$supports_host_update"; then
				if [[ "$platform" == Linux ]]; then
					restore_previous_service
				else
					restore_previous_launch_agent
				fi
				report_restored_database ""
				printf '%s\n' 'Orchestrator service did not become ready; inspect the service logs.' >&2
				exit 1
			fi
			if [[ "$platform" == Linux ]]; then
				systemctl --user stop ao-self-hosted.service || exit 1
			else
				launchctl bootout "gui/$(id -u)" "$plist" >/dev/null 2>&1 || true
				if launchctl print "gui/$(id -u)/dev.aoagents.self-hosted" >/dev/null 2>&1; then
					printf '%s\n' 'Could not unload the upgraded Orchestrator LaunchAgent.' >&2
					exit 1
				fi
			fi
			if converted="$(restore_failed_database)"; then
				report_restored_database "$converted"
				if [[ "$platform" == Linux ]]; then
					systemctl --user restart ao-self-hosted.service || exit 1
				else
					launchctl bootstrap "gui/$(id -u)" "$plist" || exit 1
				fi
				if wait_for_desktop_host 30 "$host_root/current/resources/daemon/ao"; then
					printf '%s\n' 'The previous Orchestrator service is ready.' >&2
				fi
			fi
		fi
		printf '%s\n' 'Orchestrator service did not become ready; inspect the service logs.' >&2
		exit 1
	fi
fi
desktop_rollback_pending=false
if "$upgrade"; then
	install_cli_link
	prune_old_releases
	printf 'Updated Orchestrator host to %s\n' "$("$host_root/current/resources/daemon/ao" version)"
	exit 0
fi

args=("${share[@]}")
"$tunnel" && args=(remote-host enable --tunnel-only)
enable_output="$("$host_root/current/resources/daemon/ao" "${args[@]}")"
addresses=()
password=""
while IFS= read -r line; do
	case "$line" in
		"Address: "*) addresses+=("$line") ;;
		"Password: "*) password="${line#Password: }" ;;
		# A fresh code is printed with the pairing details at the end.
		"Pairing code: "* | "One device can use it"*) ;;
		*) printf '%s\n' "$line" ;;
	esac
done <<< "$enable_output"
install_cli_link
prune_old_releases
if "$tunnel" && [[ "$enable_output" != *"Address: https://"* ]]; then
	address=""
	for attempt in {1..60}; do
		[[ "$enable_output" == *"Tunnel unavailable:"* ]] && break
		if status_output="$("$host_root/current/resources/daemon/ao" "${remote_status[@]}" 2>/dev/null)"; then
			while IFS= read -r line; do
				if [[ "$line" == "Address: https://"* ]]; then
					address="$line"
					break
				fi
			done <<< "$status_output"
			[[ "$status_output" == *"Tunnel unavailable:"* ]] && break
		fi
		[[ -n "$address" ]] && break
		sleep 1
	done
	if [[ -n "$address" ]]; then
		addresses+=("$address")
	else
		printf '\nTunnel address is not ready. On this host, run: %s %s\n' "$host_root/current/resources/daemon/ao" "${remote_status[*]}"
		printf '%s\n' 'Add the host on your laptop once status shows its HTTPS address.'
		exit 1
	fi
fi
# At a terminal, sign in from any device instead of copying a password: the
# host then appears on every desktop and phone signed in to that AO account.
# A release without `link`, or a sign-in that does not finish, falls back to
# the pairing details below.
# Without a terminal (an agent over SSH), say how to link instead.
# A release without `link` exits 0 for it too, printing its parent's help, so
# look for a flag only `link` has.
link_help="$("$host_root/current/resources/daemon/ao" "${login[@]}" --help 2>/dev/null || true)"
# An upgrade of a linked host keeps its account; its devices already list it.
if "$tunnel" && [[ "$enable_output" == *"Linked to an Orchestrator account"* || "$enable_output" == *"Linked to an AO account"* ]]; then
	printf '\n%s\n' "${addresses[@]}"
	exit 0
fi
if "$tunnel" && [[ "$link_help" == *--no-qr* ]]; then
	if [[ -t 1 ]]; then
		printf '\n%s\n' 'Press Ctrl-C to skip signing in and see the pairing details instead.'
		# Ctrl-C ends only the sign-in; this script goes on to the details.
		trap ':' INT
		linked=true
		"$host_root/current/resources/daemon/ao" "${login[@]}" || linked=false
		trap - INT
		"$linked" && exit 0
	fi
	printf '\nThe host is not linked to an Orchestrator account. To link it, run: %s %s\n' "$host_root/current/resources/daemon/ao" "${login[*]}"
	printf '%s\n' 'Or pair it by hand with these details.'
fi
# A one-time pairing code, made now so its 10 minutes start here. A release
# without `pair` prints its parent's help, and the password is shown instead.
code=""
if pair_output="$("$host_root/current/resources/daemon/ao" "${pair[@]}" 2>/dev/null)"; then
	while IFS= read -r line; do
		[[ "$line" == "Pairing code: "* ]] && code="${line#Pairing code: }"
	done <<< "$pair_output"
fi
printf '\nPair this host\n\n'
printf '%s\n' "${addresses[@]}"
if [[ -n "$code" ]]; then
	printf '\nPairing code: %s\n' "$code"
	printf 'One device can use it, within 10 minutes. For another, run: %s %s\n\n' "$host_root/current/resources/daemon/ao" "${pair[*]}"
else
	printf '\nPassword: %s\n\n' "$password"
fi
printf 'On your laptop: Settings → Remote hosts → Add host.\n'
