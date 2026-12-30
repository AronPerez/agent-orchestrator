#!/usr/bin/env bash
# The one piece of install-desktop-app.sh that is testable off a Mac: which
# GitHub owner/repo it bakes into the app's update feed. --print-release-repo
# answers before the macOS guard, with `git` stubbed to return each remote shape.
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/install-desktop-app.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
printf '%s\n' '#!/bin/sh' 'printf "%s\n" "$TEST_REMOTE_URL"' > "$tmp/bin/git"
chmod +x "$tmp/bin/git"

print_repo() {
	env -u AO_RELEASE_REPO PATH="$tmp/bin:$PATH" TEST_REMOTE_URL="$1" /bin/bash "$script" --print-release-repo 2> "$tmp/err"
}
expect() {
	[[ "$1" == "$2" ]] || { printf 'expected %q, got %q\n' "$2" "$1" >&2; exit 1; }
}
make_built_app() {
	case "$(uname -m)" in arm64) arch=arm64 ;; *) arch=x64 ;; esac
	repo="$tmp/repo"
	mkdir -p "$repo/scripts"
	cp "$script" "$repo/scripts/"
	app="$repo/frontend/out/Agent Orchestrator-darwin-$arch/Agent Orchestrator.app"
	mkdir -p "$app/Contents/MacOS"
	printf 'plist\n' > "$app/Contents/Info.plist"
	printf 'binary\n' > "$app/Contents/MacOS/agent-orchestrator"
	printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/codesign"
	chmod +x "$tmp/bin/codesign"
}

case "${1:-}" in
	env)
		# An explicit AO_RELEASE_REPO wins over whatever the remote says.
		out="$(env PATH="$tmp/bin:$PATH" TEST_REMOTE_URL="https://github.com/AronPerez/agent-orchestrator.git" AO_RELEASE_REPO="someone/else" /bin/bash "$script" --print-release-repo)"
		expect "$out" "someone/else"
		;;
	https)
		expect "$(print_repo 'https://github.com/AronPerez/agent-orchestrator.git')" "AronPerez/agent-orchestrator"
		expect "$(print_repo 'https://github.com/AronPerez/agent-orchestrator')" "AronPerez/agent-orchestrator"
		;;
	ssh)
		expect "$(print_repo 'git@github.com:Owner/Repo.git')" "Owner/Repo"
		expect "$(print_repo 'ssh://git@github.com/Owner/Repo.git')" "Owner/Repo"
		;;
	unknown)
		# Not GitHub: say so, print nothing, and let forge keep its own default.
		expect "$(print_repo 'https://example.com/x/y.git')" ""
		grep -q 'could not derive' "$tmp/err" || { cat "$tmp/err" >&2; printf '%s\n' 'missing warning for an unrecognized remote' >&2; exit 1; }
		;;
	build)
		# The install uses only the .app, so it packages instead of making the
		# zip and dmg. prepackage must build everything premake does, or the
		# installed app would miss a bundled resource.
		frontend="$(cd "$(dirname "$script")/../frontend" && pwd)"
		node -e 'const s = require(process.argv[1]).scripts; if (s.prepackage !== s.premake) { console.error(`prepackage differs from premake:\n  ${s.prepackage}\n  ${s.premake}`); process.exit(1); }' "$frontend/package.json"
		if [[ "$(uname -s)" != Darwin ]]; then printf 'PASS %s (package.json only; the build step needs macOS)\n' "$1"; exit 0; fi
		printf '%s\n' '#!/bin/sh' 'printf "%s\n" "$*" > "$TEST_NPM_ARGS"' 'exit 1' > "$tmp/bin/npm"
		chmod +x "$tmp/bin/npm"
		if env PATH="$tmp/bin:$PATH" TEST_REMOTE_URL="https://github.com/AronPerez/agent-orchestrator.git" TEST_NPM_ARGS="$tmp/npm-args" \
			/bin/bash "$script" --dest "$tmp/dest" --no-daemon --no-launch > /dev/null 2>&1; then
			printf '%s\n' 'expected the stubbed build to stop the install' >&2; exit 1
		fi
		expect "$(cat "$tmp/npm-args")" "run package"
		;;
	copy)
		# The install clones the bundle (cp -c) and falls back to a plain copy,
		# after removing any partial clone, when cloning fails.
		if [[ "$(uname -s)" != Darwin ]]; then printf 'PASS %s (skipped: needs macOS)\n' "$1"; exit 0; fi
		make_built_app
		# cp: log every call; with TEST_CLONE_FAILS, leave a partial clone and fail.
		printf '%s\n' '#!/bin/sh' 'printf "%s\n" "$*" >> "$TEST_CP_LOG"' \
			'if [ -n "$TEST_CLONE_FAILS" ] && [ "$1" = "-cR" ]; then mkdir -p "$3/Agent Orchestrator.app/Contents"; : > "$3/Agent Orchestrator.app/Contents/partial"; exit 1; fi' \
			'exec /bin/cp "$@"' > "$tmp/bin/cp"
		chmod +x "$tmp/bin/cp"
		install_app() {
			rm -rf "$tmp/dest" "$tmp/cp.log"; mkdir -p "$tmp/dest"
			env PATH="$tmp/bin:$PATH" TEST_REMOTE_URL="https://github.com/AronPerez/agent-orchestrator.git" TEST_CP_LOG="$tmp/cp.log" "$@" \
				/bin/bash "$repo/scripts/install-desktop-app.sh" --skip-build --no-daemon --no-launch --dest "$tmp/dest" > "$tmp/out" 2>&1 \
				|| { cat "$tmp/out" >&2; exit 1; }
			installed="$tmp/dest/Agent Orchestrator.app"
			expect "$(cat "$installed/Contents/MacOS/agent-orchestrator")" "binary"
		}
		install_app
		expect "$(head -1 "$tmp/cp.log")" "-cR $app $tmp/dest/"
		install_app TEST_CLONE_FAILS=1
		expect "$(sed -n 2p "$tmp/cp.log")" "-R $app $tmp/dest/"
		[[ ! -e "$installed/Contents/partial" ]] || { printf '%s\n' 'the partial clone was not removed before the fallback copy' >&2; exit 1; }
		;;
	daemon)
		# An app-only install must still upgrade ~/.ao/host when the app launches
		# its daemon from there, or the old daemon cannot open a migrated database.
		if [[ "$(uname -s)" != Darwin ]]; then printf 'PASS %s (skipped: needs macOS)\n' "$1"; exit 0; fi
		make_built_app
		printf '%s\n' '#!/bin/sh' 'printf "%s\n" "$*" > "$TEST_SETUP_ARGS"' > "$repo/scripts/setup-self-hosted.sh"
		printf '%s\n' '#!/bin/sh' '[ "$*" = "getenv AO_DAEMON_COMMAND" ] && printf "%s\n" "$TEST_DAEMON_COMMAND"' 'exit 0' > "$tmp/bin/launchctl"
		printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/open"
		chmod +x "$repo/scripts/setup-self-hosted.sh" "$tmp/bin/launchctl" "$tmp/bin/open"
		setup_args() {
			local command="$1" login_item="$2"; shift 2
			rm -rf "$tmp/dest" "${tmp:?}/home" "$tmp/setup-args"; mkdir -p "$tmp/dest" "$tmp/home/Library/LaunchAgents"
			[[ -z "$login_item" ]] || printf '%s\n' "$login_item" > "$tmp/home/Library/LaunchAgents/dev.agent-orchestrator.env.plist"
			env -u AO_HOST_INSTALL_DIR HOME="$tmp/home" PATH="$tmp/bin:$PATH" TEST_REMOTE_URL="https://github.com/AronPerez/agent-orchestrator.git" \
				TEST_DAEMON_COMMAND="$command" TEST_SETUP_ARGS="$tmp/setup-args" \
				/bin/bash "$repo/scripts/install-desktop-app.sh" --skip-build --dest "$tmp/dest" "$@" > "$tmp/out" 2>&1 \
				|| { cat "$tmp/out" >&2; exit 1; }
			cat "$tmp/setup-args" 2>/dev/null || true
		}
		installed="$tmp/dest/Agent Orchestrator.app"
		host_command="exec '$tmp/home/.ao/host/current/resources/daemon/ao' daemon"
		login_item="launchctl setenv AO_DAEMON_COMMAND \"exec '\$HOME/.ao/host/current/resources/daemon/ao' daemon\""
		expect "$(setup_args "$host_command" '' --upgrade-daemon)" "--app $installed --upgrade --launch-app"
		expect "$(setup_args "$host_command" '' --upgrade-daemon --no-launch)" "--app $installed --upgrade"
		expect "$(setup_args '' "$login_item" --upgrade-daemon)" "--app $installed --upgrade --launch-app"
		expect "$(setup_args '' '' --upgrade-daemon)" ""
		expect "$(setup_args 'exec /opt/custom/ao daemon' '' --upgrade-daemon)" ""
		expect "$(setup_args "$host_command" '' --no-daemon)" ""
		expect "$(setup_args "$host_command" '' --no-launch)" "--app $installed"
		;;
	old-app-still-running|old-app-quits|old-app-hidden|old-app-pid-reused|old-app-executable-changed)
		if [[ "$(uname -s)" != Darwin ]]; then printf 'PASS %s (skipped: needs macOS)\n' "$1"; exit 0; fi
		make_built_app
		cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>dev.aoagents.test-installer</string>
<key>CFBundleExecutable</key><string>agent-orchestrator</string>
</dict></plist>
PLIST
		for command in xattr open; do
			printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/$command"
		done
		printf '%s\n' '#!/bin/sh' '/bin/sleep 0.05' > "$tmp/bin/sleep"
		printf '%s\n' '#!/bin/sh' '[ "$*" = "getenv AO_DAEMON_COMMAND" ] && printf "exec %s/.ao/host/current/resources/daemon/ao daemon\n" "$HOME"' 'exit 0' > "$tmp/bin/launchctl"
		printf '%s\n' '#!/bin/sh' 'echo force-quit >> "$TEST_QUIT_EVENTS"' > "$tmp/bin/pkill"
		cat > "$tmp/bin/pgrep" <<'SH'
#!/bin/sh
case "$2" in *Contents/MacOS/*) ;; *) exit 1 ;; esac
[ "$(cat "$TEST_PROCESS_STATE")" != gone ] || exit 1
printf '4242\n'
SH
		cat > "$tmp/bin/osascript" <<'SH'
#!/bin/sh
echo quit >> "$TEST_QUIT_EVENTS"
case "$TEST_QUIT_CASE" in
  old-app-quits) echo gone > "$TEST_PROCESS_STATE" ;;
  old-app-pid-reused) echo reused > "$TEST_PROCESS_STATE" ;;
  old-app-executable-changed) echo changed > "$TEST_PROCESS_STATE" ;;
esac
SH
		cat > "$tmp/bin/ps" <<'SH'
#!/bin/sh
[ "$*" = '-p 4242 -o uid= -o lstart=' ] || exit 2
stamp='Wed Dec 30 10:00:00 2026'
[ "$(cat "$TEST_PROCESS_STATE")" != reused ] || stamp='Wed Dec 30 10:00:01 2026'
printf '%s %s\n' "$(id -u)" "$stamp"
SH
		cat > "$tmp/bin/python3" <<'SH'
#!/bin/sh
[ "$*" = '- 4242' ] || exit 2
[ "$(cat "$TEST_PROCESS_STATE")" != changed ] || { printf '/unrelated/agent-orchestrator\n'; exit; }
printf '%s\n' "$TEST_OLD_EXECUTABLE"
SH
		cat > "$tmp/signal-stub" <<'SH'
kill() {
  if [[ "$*" == '-0 4242' ]]; then
    [[ "$(cat "$TEST_PROCESS_STATE")" != gone ]]
    return
  fi
  echo "signal $*" >> "$TEST_QUIT_EVENTS"
  [[ "$*" == '-TERM 4242' ]] || return 2
  if [[ "$TEST_QUIT_CASE" == old-app-hidden ]]; then
    echo gone > "$TEST_PROCESS_STATE"
  fi
}
SH
		cat > "$repo/scripts/setup-self-hosted.sh" <<'SH'
#!/bin/sh
[ "$(cat "$TEST_PROCESS_STATE")" = gone ] || exit 2
echo setup >> "$TEST_QUIT_EVENTS"
echo upgraded > "$TEST_SERVICE_STATE"
SH
		chmod +x "$tmp/bin/"* "$repo/scripts/setup-self-hosted.sh"
		installed="$tmp/dest/Agent Orchestrator.app"
		mkdir -p "$tmp/home" "$installed/Contents/MacOS"
		cp "$app/Contents/Info.plist" "$installed/Contents/"
		printf 'old app\n' > "$installed/old-build"
		printf 'running\n' > "$tmp/process"
		printf 'prior\n' > "$tmp/service"
		result=0
		env HOME="$tmp/home" PATH="$tmp/bin:$PATH" AO_RELEASE_REPO=example/test APPLE_SIGNING_IDENTITY=synthetic \
			BASH_ENV="$tmp/signal-stub" TEST_QUIT_EVENTS="$tmp/quit-events" TEST_QUIT_CASE="$1" \
			TEST_OLD_EXECUTABLE="$(cd "$installed/Contents/MacOS" && pwd -P)/agent-orchestrator" \
			TEST_PROCESS_STATE="$tmp/process" TEST_SERVICE_STATE="$tmp/service" \
			/bin/bash "$repo/scripts/install-desktop-app.sh" --skip-build --upgrade-daemon --dest "$tmp/dest" > "$tmp/out" 2>&1 || result=$?
		if [[ "$1" == old-app-quits || "$1" == old-app-hidden ]]; then
			[[ "$result" == 0 && ! -f "$installed/old-build" ]] || { cat "$tmp/out" >&2; exit 1; }
			expected=quit
			[[ "$1" != old-app-hidden ]] || expected+=$'\nsignal -TERM 4242'
			expect "$(cat "$tmp/quit-events")" "$expected"$'\nsetup'
			expect "$(cat "$tmp/service")" upgraded
		else
			[[ "$result" != 0 && -f "$installed/old-build" ]] || { cat "$tmp/out" >&2; exit 1; }
			expected=quit
			[[ "$1" != old-app-still-running ]] || expected+=$'\nsignal -TERM 4242'
			expect "$(cat "$tmp/quit-events")" "$expected"
			expect "$(cat "$tmp/service")" prior
			grep -q 'Quit Orchestrator Completely' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		fi
		;;
	*) printf 'Usage: %s {env|https|ssh|unknown|build|copy|daemon|old-app-still-running|old-app-quits|old-app-hidden|old-app-pid-reused|old-app-executable-changed}\n' "$0" >&2; exit 2 ;;
esac
printf 'PASS %s\n' "$1"
