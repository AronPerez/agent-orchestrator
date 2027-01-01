#!/usr/bin/env bash
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/setup-self-hosted.sh"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/ao-installer-test.XXXXXXXX")"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/pkg/resources/daemon" "$tmp/pkg/resources/acp-runtime/node/bin" \
	"$tmp/pkg/resources/acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist"

# Keep systemctl absent even when the test runner has it installed.
for tool in chmod cp date dirname git gzip ln mkdir mktemp python3 readlink rm rmdir sleep tar; do
	ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
done
printf '%s\n' '#!/bin/sh' 'case "$1" in' \
	'  -u) echo 1000 ;;' '  -un) echo ao ;;' 'esac' > "$tmp/bin/id"
printf '%s\n' '#!/bin/sh' 'case "$1" in' \
	'  -s) echo Linux ;;' '  -m) echo "${TEST_UNAME_M:-x86_64}" ;;' 'esac' > "$tmp/bin/uname"
printf '%s\n' '#!/bin/sh' '[ "${TEST_GLIBC:-2.35}" = none ] && exit 1' 'echo "glibc ${TEST_GLIBC:-2.35}"' > "$tmp/bin/getconf"
chmod +x "$tmp/bin/getconf"
printf '%s\n' '#!/bin/sh' 'case "$1" in' \
	'  host-update)' \
	'    if [ "${TEST_AO_UNVERIFIED_CAPABILITY:-}" = 1 ]; then exit 126; fi' \
	'    if [ "${TEST_AO_LEGACY_CANDIDATE:-}" = 1 ]; then' \
	'      if [ "${3:-}" = --help ]; then printf "%s\n" "Usage:" "  ao [command]"; exit 0; fi' \
	'      printf "%s\n" '\''unknown command "host-update"'\'' >&2' \
	'      exit 1' \
	'    fi' \
	'    if [ "$2" = prepare ] && [ "${3:-}" = --help ]; then printf "%s\n" "  --staged"; exit 0; fi' \
	'    if [ "$2" = prepare ] && [ "${TEST_AO_PREPARE_REFUSE:-}" = 1 ]; then' \
	'      echo "cannot prepare host update before verifying data directory lock support" >&2; exit 1' \
	'    fi' \
	'    if [ "$2" = prepare ] && [ "${TEST_AO_LOCK_UNSUPPORTED:-}" = 1 ]; then' \
	'      echo "Automatic recovery is unavailable because the data folder does not support file locking." >&2' \
	'      echo lock-unsupported; exit 0' \
	'    fi' \
	'    if [ "$2" = restore ]; then' \
	'      [ "${TEST_AO_RESTORE_REFUSE:-}" != 1 ] || exit 1' \
	'      [ "$3" = --installer ] && [ -n "${TEST_AO_RESTORE_TARGET:-}" ] || exit 1' \
	'      release="$(readlink "$TEST_AO_HOST_ROOT/current")" || exit 1' \
	'      [ "$release" != "$TEST_AO_RESTORE_TARGET" ] || exit 1' \
	'      if [ "${TEST_AO_REMOVE_CANDIDATE:-0}" = 1 ]; then' \
	'        [ "${4:-}" = --prepared-release ] && [ "${5:-}" = "$release" ] && [ "$0" != "$release/resources/daemon/ao" ] && [ ! -e "$release/resources/daemon/ao" ] || exit 1' \
	'        echo packaged-recovery >> "$TEST_LAUNCHCTL_LOG"' \
	'      else' \
	'        [ "$0" = "$release/resources/daemon/ao" ] || exit 1' \
	'      fi' \
	'      ln -sfn "$TEST_AO_RESTORE_TARGET" "$TEST_AO_HOST_ROOT/current" || exit 1' \
	'      printf '\''{"converted_database":""}\n'\''' \
	'    fi ;;' \
	'  status)' \
	'    if [ -n "${TEST_AO_BLOCK_FILE:-}" ]; then' \
	'      : > "${TEST_AO_BLOCK_FILE}.ready"' \
	'      while [ ! -e "${TEST_AO_BLOCK_FILE}.go" ]; do /bin/sleep 0.02; done' \
	'    fi' \
	'    if [ "${TEST_AO_READY_AFTER_INSTALL:-}" = 1 ] && [ -L "$TEST_AO_HOST_ROOT/current" ]; then' \
	'      TEST_AO_STATE=ready TEST_AO_EXE="$TEST_AO_HOST_ROOT/current/resources/daemon/ao"' \
	'    fi' \
	'    if [ -n "${TEST_AO_READY_FOR_TARGET:-}" ] && [ "$(readlink "$TEST_AO_HOST_ROOT/current")" = "$TEST_AO_READY_FOR_TARGET" ]; then' \
	'      TEST_AO_STATE=ready TEST_AO_EXE="$TEST_AO_HOST_ROOT/current/resources/daemon/ao"' \
	'    fi' \
	'    if [ -n "${TEST_AO_READY_AFTER_POLLS:-}" ] && [ -L "$TEST_AO_HOST_ROOT/current" ]; then' \
	'      echo poll >> "$TEST_AO_POLL_LOG"' \
	'      if [ "$(/usr/bin/wc -l < "$TEST_AO_POLL_LOG")" -ge "$TEST_AO_READY_AFTER_POLLS" ]; then' \
	'        TEST_AO_STATE=ready TEST_AO_EXE="$TEST_AO_HOST_ROOT/current/resources/daemon/ao"' \
	'      fi' \
	'    fi' \
	'    printf '\''{"state":"%s","executablePath":"%s","pid":4321}\n'\'' "${TEST_AO_STATE:-stopped}" "${TEST_AO_EXE:-}" ;;' \
	'  remote|remote-host)' \
	'    [ "$1" = remote ] && [ -n "${TEST_AO_LEGACY:-}" ] && exit 1' \
	'    [ "$1" = remote ] && [ -z "${2:-}" ] && set -- remote status' \
	'    [ "$1" = remote ] && [ "$2" = on ] && set -- remote link "${3:-}"' \
	'    if [ -n "${TEST_AO_TUNNEL_PAIRING:-}" ]; then' \
	'      case "$2" in' \
	'        enable) if [ "$TEST_AO_TUNNEL_PAIRING" = unavailable ]; then' \
	'                  printf "Remote host enabled\nHost ID: h_test\nTunnel unavailable: cloudflared missing\nPassword: test-secret\n"' \
	'                elif [ "$TEST_AO_TUNNEL_PAIRING" = code ]; then' \
	'                  printf "Remote host enabled\nHost ID: h_test\nTunnel: starting; run status for the HTTPS address\nPairing code: stale-code\nOne device can use it, within 10 minutes.\n"' \
	'                elif [ "$TEST_AO_TUNNEL_PAIRING" = linked ]; then' \
	'                  printf "Remote host enabled\nHost ID: h_test\nLinked to an Orchestrator account: its signed-in devices list this machine.\nAddress: https://h-test.useao.dev:443\nPassword: test-secret\n"' \
	'                else' \
	'                  printf "Remote host enabled\nHost ID: h_test\nTunnel: starting; run status for the HTTPS address\nPassword: test-secret\n"' \
	'                fi ;;' \
	'        status) printf "Remote host enabled\nHost ID: h_test\nAddress: https://example.trycloudflare.com:443\nPassword: test-secret\n" ;;' \
	'        link) [ "$3" = --help ] && echo "  --no-qr   Do not print a QR code" ;;' \
	'        pair) [ "$TEST_AO_TUNNEL_PAIRING" = code ] && printf "Address: https://example.trycloudflare.com:443\nPairing code: fresh-code\nOne device can use it, within 10 minutes.\n" ;;' \
	'      esac' \
	'    fi ;;' \
	'  daemon) printf "%s\n" "$PATH" > "$TEST_SERVICE_PATH_CAPTURE" ;;' \
	'  stop)' \
	'    if [ -n "${TEST_LAUNCHCTL_LOG:-}" ]; then echo stop >> "$TEST_LAUNCHCTL_LOG"; fi' \
	'    [ -z "${TEST_AO_STOP_FAIL:-}" ] ;;' \
	'  version) exit 0 ;;' 'esac' > "$tmp/pkg/resources/daemon/ao"
printf '%s\n' '#!/bin/sh' 'echo v22.0.0' > "$tmp/pkg/resources/acp-runtime/node/bin/node"
: > "$tmp/pkg/resources/acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"
chmod +x "$tmp/bin/id" "$tmp/bin/uname" "$tmp/pkg/resources/daemon/ao" \
	"$tmp/pkg/resources/acp-runtime/node/bin/node"

bundle="$tmp/host.tar.gz"
case "${1:-}" in
	release-channels)
		for tool in awk find shasum; do
			ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
		done
		printf '%s\n' '#!/bin/sh' 'cp -R "$TEST_RELEASE_PACKAGE" squashfs-root' > "$tmp/app.AppImage"
		digest="$(shasum -a 256 "$tmp/app.AppImage" | awk '{print $1}')"
		python3 - "$tmp" "$digest" <<'PY'
import json, pathlib, sys
root = pathlib.Path(sys.argv[1])
asset = {"name": "agent-orchestrator-linux-x64.AppImage", "browser_download_url": "https://example.test/stable", "digest": "sha256:" + sys.argv[2]}
stable = {"tag_name": "v1.0.0", "prerelease": False, "draft": False, "published_at": "2026-10-10T00:00:00Z", "assets": [asset]}
def nightly(tag, date, url):
    return dict(stable, tag_name=tag, prerelease=True, published_at=date, assets=[dict(asset, browser_download_url=url)])
old = nightly("v1.0.0-nightly.old", "2026-10-07T00:00:00Z", "https://example.test/old")
new = nightly("v1.0.0-nightly.new", "2026-10-08T00:00:00Z", "https://example.test/new")
draft = dict(new, draft=True, published_at="2026-10-11T00:00:00Z")
beta = dict(new, tag_name="v1.0.0-beta.1", published_at="2026-10-12T00:00:00Z")
fixtures = {"stable": stable, "nightly": [old, stable, draft, beta, new], "empty": [stable, draft, beta],
            "missing-asset": [dict(new, assets=[])], "missing-digest": [dict(new, assets=[dict(asset, digest=None)])],
            "bad-digest": [dict(new, assets=[dict(asset, digest="sha256:" + "0" * 64)])]}
for name, data in fixtures.items():
    (root / (name + ".json")).write_text(json.dumps(data))
PY
		printf '%s\n' '#!/bin/sh' \
			'while [ "$#" -gt 0 ]; do case "$1" in -o) out="$2"; shift 2 ;; https://*) url="$1"; shift ;; --retry) shift 2 ;; *) shift ;; esac; done' \
			'echo "$url" >> "$TEST_CURL_LOG"' \
			'case "$url" in' \
			'  */releases/latest)' \
			'    if [ "$TEST_RELEASE_CASE" = unpublished ]; then echo 404; exit 22; fi' \
			'    cp "$TEST_RELEASE_FIXTURES/stable.json" "$out" ;;' \
			'  */releases\?per_page=100) cp "$TEST_RELEASE_FIXTURES/$TEST_RELEASE_CASE.json" "$out" ;;' \
			'  https://example.test/*) cp "$TEST_RELEASE_FIXTURES/app.AppImage" "$out" ;;' \
			'  *) exit 1 ;;' 'esac' > "$tmp/bin/curl"
		chmod +x "$tmp/bin/curl"
		for fixture in stable unpublished nightly empty missing-asset missing-digest bad-digest; do
			args=(--install-only)
			[[ "$fixture" == stable || "$fixture" == unpublished ]] || args+=(--nightly)
			result=0
			env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host-$fixture" TEST_RELEASE_PACKAGE="$tmp/pkg" \
				TEST_RELEASE_FIXTURES="$tmp" TEST_RELEASE_CASE="$fixture" TEST_CURL_LOG="$tmp/$fixture.urls" \
				/bin/bash "$script" "${args[@]}" > "$tmp/out" 2>&1 || result=$?
			case "$fixture" in
				stable|nightly)
					[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
					[[ -d "$(readlink "$tmp/host-$fixture/current")" ]]
					expected=stable
					[[ "$fixture" == stable ]] || expected=new
					grep -Fxq "https://example.test/$expected" "$tmp/$fixture.urls"
					# Fork installs read the fork's releases, never upstream's.
					grep -q '^https://api.github.com/repos/AronPerez/agent-orchestrator/releases' "$tmp/$fixture.urls"
					;;
				*)
					[[ "$result" != 0 && ! -e "$tmp/host-$fixture/current" ]]
					case "$fixture" in
						unpublished)
							[[ "$result" == 22 ]]
							grep -q 'No published stable release visible for AronPerez/agent-orchestrator' "$tmp/out"
							grep -q -- '--app' "$tmp/out"
							grep -q -- '--bundle' "$tmp/out"
							;;
						empty) grep -q 'No published nightly release' "$tmp/out" ;;
						missing-asset|missing-digest) grep -q 'No verified release asset' "$tmp/out" ;;
						bad-digest) grep -q 'Release SHA-256 mismatch' "$tmp/out" ;;
					esac
					;;
			esac
		done
		;;
	bootstrap-nightly)
		bootstrap="${script%/*}/bootstrap-self-hosted.sh"
		ln -s /bin/bash "$tmp/bin/bash"
		for tool in apt-get sudo systemctl cloudflared; do
			printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/$tool"
			chmod +x "$tmp/bin/$tool"
		done
		printf '%s\n' '#!/bin/sh' 'printf "%s\n" "$@" > "$TEST_INSTALL_ARGS"' > "$tmp/installer"
		printf '%s\n' '#!/bin/sh' 'cp "$TEST_INSTALLER" "$4"' > "$tmp/bin/curl"
		chmod +x "$tmp/bin/curl"
		for mode in stable nightly nightly-lan; do
			args=()
			[[ "$mode" == stable ]] || args+=(--nightly)
			[[ "$mode" != nightly-lan ]] || args+=(--lan)
			env PATH="$tmp/bin" TEST_INSTALLER="$tmp/installer" TEST_INSTALL_ARGS="$tmp/args" \
				/bin/bash "$bootstrap" "${args[@]}" > "$tmp/out" 2>&1 || { cat "$tmp/out" >&2; exit 1; }
			if [[ "$mode" == stable ]]; then
				if grep -q -- '--nightly' "$tmp/args"; then exit 1; fi
			else
				grep -Fxq -- '--nightly' "$tmp/args"
			fi
			if [[ "$mode" == nightly-lan ]]; then
				if grep -q -- '--tunnel' "$tmp/args"; then exit 1; fi
			else
				grep -Fxq -- '--tunnel' "$tmp/args"
			fi
		done
		for entry in "$script" "$bootstrap"; do
			option=--bundle
			[[ "$entry" == "$script" ]] || option=--source-ref
			result=0
			/bin/bash "$entry" --nightly "$option" main > "$tmp/out" 2>&1 || result=$?
			[[ "$result" == 2 ]]
			grep -q 'cannot be combined' "$tmp/out"
		done
		;;
	release-arm64)
		for tool in awk find shasum; do
			ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
		done
		COPYFILE_DISABLE=1 tar -czf "$tmp/host-package.tar.gz" -C "$tmp/pkg" resources
		digest="$(shasum -a 256 "$tmp/host-package.tar.gz" | awk '{print $1}')"
		python3 - "$tmp" "$digest" <<'PY'
import json, pathlib, sys
root = pathlib.Path(sys.argv[1])
appimage = {"name": "agent-orchestrator-linux-x64.AppImage", "browser_download_url": "https://example.test/x64", "digest": "sha256:" + "1" * 64}
host = {"name": "ao-host-linux-arm64.tar.gz", "browser_download_url": "https://example.test/arm64", "digest": "sha256:" + sys.argv[2]}
release = {"tag_name": "v1.0.0", "prerelease": False, "draft": False, "published_at": "2026-10-10T00:00:00Z"}
(root / "arm64.json").write_text(json.dumps(dict(release, assets=[appimage, host])))
(root / "arm64-missing.json").write_text(json.dumps(dict(release, assets=[appimage])))
PY
		printf '%s\n' '#!/bin/sh' \
			'while [ "$#" -gt 0 ]; do case "$1" in -o) out="$2"; shift 2 ;; https://*) url="$1"; shift ;; --retry) shift 2 ;; *) shift ;; esac; done' \
			'echo "$url" >> "$TEST_CURL_LOG"' \
			'case "$url" in' \
			'  */releases/latest) cp "$TEST_RELEASE_FIXTURES/$TEST_RELEASE_CASE.json" "$out" ;;' \
			'  https://example.test/arm64) cp "$TEST_RELEASE_FIXTURES/host-package.tar.gz" "$out" ;;' \
			'  *) exit 1 ;;' 'esac' > "$tmp/bin/curl"
		chmod +x "$tmp/bin/curl"
		for fixture in arm64 arm64-missing; do
			result=0
			env PATH="$tmp/bin" TEST_UNAME_M=aarch64 AO_HOST_INSTALL_DIR="$tmp/host-$fixture" \
				TEST_RELEASE_FIXTURES="$tmp" TEST_RELEASE_CASE="$fixture" TEST_CURL_LOG="$tmp/$fixture.urls" \
				/bin/bash "$script" --install-only > "$tmp/out" 2>&1 || result=$?
			if [[ "$fixture" == arm64 ]]; then
				[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
				[[ -x "$(readlink "$tmp/host-$fixture/current")/resources/daemon/ao" ]]
				grep -Fxq https://example.test/arm64 "$tmp/$fixture.urls"
			else
				[[ "$result" != 0 && ! -e "$tmp/host-$fixture/current" ]]
				grep -q 'No verified release asset: ao-host-linux-arm64.tar.gz; this release predates Linux arm64 support' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
				grep -q 'build from source with bootstrap-fork-host.sh --ref develop' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			fi
		done
		result=0
		env PATH="$tmp/bin" TEST_UNAME_M=riscv64 AO_HOST_INSTALL_DIR="$tmp/host-riscv64" \
			/bin/bash "$script" --install-only > "$tmp/out" 2>&1 || result=$?
		[[ "$result" == 1 ]] && grep -q 'Unsupported host platform: Linux/riscv64' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		;;
	bootstrap-arch)
		bootstrap="${script%/*}/bootstrap-self-hosted.sh"
		ln -s /bin/bash "$tmp/bin/bash"
		for tool in head sort; do
			ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
		done
		for tool in apt-get sudo systemctl cloudflared; do
			printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/$tool"
			chmod +x "$tmp/bin/$tool"
		done
		printf '%s\n' '#!/bin/sh' 'printf "%s\n" "$@" > "$TEST_INSTALL_ARGS"' > "$tmp/installer"
		# The installer download succeeds; a branch build stops at its first toolchain download.
		printf '%s\n' '#!/bin/sh' 'echo "$2" >> "$TEST_CURL_LOG"' \
			'case "$2" in https://go.dev/*|https://nodejs.org/*) exit 1 ;; esac' \
			'cp "$TEST_INSTALLER" "$4"' > "$tmp/bin/curl"
		chmod +x "$tmp/bin/curl"
		for machine in x86_64 aarch64 riscv64; do
			run_bootstrap() {
				env PATH="$tmp/bin" HOME="$tmp/home-$machine" TEST_UNAME_M="$machine" TEST_INSTALLER="$tmp/installer" \
					TEST_INSTALL_ARGS="$tmp/args-$machine" TEST_CURL_LOG="$tmp/curl-$machine" \
					/bin/bash "$bootstrap" "$@" > "$tmp/out" 2>&1
			}
			result=0
			run_bootstrap || result=$?
			if [[ "$machine" == riscv64 ]]; then
				[[ "$result" == 1 ]] && grep -q 'supports Linux on x64 or arm64 only' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
				[[ ! -e "$tmp/args-$machine" ]]
				continue
			fi
			[[ "$result" == 0 && -f "$tmp/args-$machine" ]] || { cat "$tmp/out" >&2; exit 1; }
			go_arch=amd64
			[[ "$machine" == aarch64 ]] && go_arch=arm64
			result=0
			run_bootstrap --source-ref main || result=$?
			[[ "$result" != 0 ]]
			grep -q "^https://go.dev/dl/go[0-9.]*\.linux-$go_arch\.tar\.gz$" "$tmp/curl-$machine" || {
				cat "$tmp/out" "$tmp/curl-$machine" >&2; exit 1;
			}
		done
		;;
	bootstrap-dnf)
		bootstrap="${script%/*}/bootstrap-self-hosted.sh"
		ln -s /bin/bash "$tmp/bin/bash"
		for tool in head sort; do
			ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
		done
		for tool in dnf systemctl; do
			printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/$tool"
			chmod +x "$tmp/bin/$tool"
		done
		# Reads stdin for `tee`, so the piped curl mock never writes to a closed pipe.
		printf '%s\n' '#!/bin/sh' 'echo "$*" >> "$TEST_SUDO_LOG"' \
			'if [ "$1" = tee ]; then while read -r _; do :; done; fi' > "$tmp/bin/sudo"
		printf '%s\n' '#!/bin/sh' 'printf "%s\n" "$@" > "$TEST_INSTALL_ARGS"' > "$tmp/installer"
		printf '%s\n' '#!/bin/sh' 'echo "$2" >> "$TEST_CURL_LOG"' \
			'case "$2" in https://go.dev/*|https://nodejs.org/*) exit 1 ;; esac' \
			'if [ "$3" = -o ]; then cp "$TEST_INSTALLER" "$4"; else echo "[repo]"; fi' > "$tmp/bin/curl"
		chmod +x "$tmp/bin/sudo" "$tmp/bin/curl"
		run_bootstrap() {
			env PATH="$tmp/bin" HOME="$tmp/home" TEST_INSTALLER="$tmp/installer" TEST_INSTALL_ARGS="$tmp/args" \
				TEST_SUDO_LOG="$tmp/sudo" TEST_CURL_LOG="$tmp/curl" TEST_GLIBC="${TEST_GLIBC:-2.35}" \
				/bin/bash "$bootstrap" "$@" > "$tmp/out" 2>&1
		}
		run_bootstrap || { cat "$tmp/out" >&2; exit 1; }
		for want in 'tee /etc/yum.repos.d/gh-cli.repo' 'dnf install -y ca-certificates gh git python3 tar' \
			'tee /etc/yum.repos.d/cloudflared.repo' 'dnf install -y cloudflared'; do
			grep -Fxq "$want" "$tmp/sudo" || { printf 'missing: %s\n' "$want" >&2; cat "$tmp/sudo" >&2; exit 1; }
		done
		! grep -q 'apt' "$tmp/sudo" || { cat "$tmp/sudo" >&2; exit 1; }
		[[ -f "$tmp/args" ]]
		: > "$tmp/sudo"
		result=0
		run_bootstrap --source-ref main || result=$?
		[[ "$result" != 0 ]]
		grep -Fxq 'dnf install -y gcc gcc-c++ make pkgconf-pkg-config xz' "$tmp/sudo" || { cat "$tmp/sudo" "$tmp/out" >&2; exit 1; }
		for glibc in 2.28 none; do
			: > "$tmp/sudo"
			result=0
			TEST_GLIBC="$glibc" run_bootstrap || result=$?
			[[ "$result" == 1 && ! -s "$tmp/sudo" ]] || { cat "$tmp/out" >&2; exit 1; }
			grep -q "needs glibc 2.34 or newer.*found: ${glibc/2.28/glibc 2.28}$" "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		done
		rm "$tmp/bin/dnf"
		result=0
		run_bootstrap || result=$?
		[[ "$result" == 1 ]] && grep -q 'needs apt-get (Ubuntu, Debian) or dnf' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		;;
	no-systemd)
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		if env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1; then
			printf '%s\n' 'default install without systemd succeeded' >&2; exit 1
		fi
		grep -q 'systemd user services are required' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		[[ ! -L "$tmp/host/current" ]]
		releases=("$tmp/host/releases"/*)
		[[ ! -e "${releases[0]}" ]]
		;;
	inactive-systemd)
		printf '%s\n' '#!/bin/sh' 'exit 1' > "$tmp/bin/systemctl"
		chmod +x "$tmp/bin/systemctl"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		if env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1; then
			printf '%s\n' 'default install without an active user service manager succeeded' >&2; exit 1
		fi
		grep -q 'systemd user services are unavailable' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		[[ ! -L "$tmp/host/current" ]]
		releases=("$tmp/host/releases"/*)
		[[ ! -e "${releases[0]}" ]]
		;;
	prune)
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		install() {
			env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_STATE="$1" TEST_AO_EXE="${2:-}" \
				/bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/out" 2>&1
		}
		install stopped
		first="$(readlink "$tmp/host/current")"
		install stopped
		second="$(readlink "$tmp/host/current")"
		install ready "$first/resources/daemon/ao"
		third="$(readlink "$tmp/host/current")"
		[[ -d "$first" && -d "$second" && -d "$third" ]]
		install stopped
		fourth="$(readlink "$tmp/host/current")"
		[[ ! -e "$first" && ! -e "$second" && -d "$third" && -d "$fourth" ]]
		releases=("$tmp/host/releases"/*)
		[[ ${#releases[@]} -eq 2 ]]
		;;
	symlinked-home)
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		mkdir "$tmp/real-home"
		ln -s "$tmp/real-home" "$tmp/home"
		install() {
			env HOME="$tmp/home" PATH="$tmp/bin" TEST_AO_STATE="$1" TEST_AO_EXE="${2:-}" \
				/bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/out" 2>&1 || { cat "$tmp/out" >&2; exit 1; }
		}
		install stopped
		first="$(cd "$tmp/home/.ao/host/current" && pwd -P)"
		[[ "$first" != "$tmp/home"/* ]]
		install ready "$first/resources/daemon/ao"
		[[ "$(cd "$tmp/home/.ao/host/current" && pwd -P)" != "$first" ]]
		install ready "$first/resources/daemon/ao"
		[[ -d "$first" ]]
		install stopped
		[[ ! -e "$first" ]]
		releases=("$tmp/home/.ao/host/releases"/*)
		[[ ${#releases[@]} -eq 2 ]]
		;;
	failed-restarts)
		printf '%s\n' '#!/bin/sh' \
			'case "$2" in' \
			'  restart)' \
			'    echo restart >> "$TEST_SYSTEMCTL_LOG"' \
			'    if [ ! -e "$TEST_SYSTEMCTL_FAIL_ONCE" ]; then : > "$TEST_SYSTEMCTL_FAIL_ONCE"; exit 1; fi ;;' \
			'esac' > "$tmp/bin/systemctl"
		chmod +x "$tmp/bin/systemctl"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/out" 2>&1
		good="$(readlink "$tmp/host/current")"
		for attempt in 1 2; do
			log="$tmp/restarts-$attempt.log"
			if env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" \
				TEST_SYSTEMCTL_LOG="$log" TEST_SYSTEMCTL_FAIL_ONCE="$tmp/fail-$attempt" \
				/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1; then
				printf '%s\n' 'simulated service restart unexpectedly succeeded' >&2; exit 1
			fi
			[[ "$(readlink "$tmp/host/current")" == "$good" ]] || { printf '%s\n' 'failed restart left the new release active' >&2; exit 1; }
			[[ "$(grep -c '^restart$' "$log")" == 2 ]] || { printf '%s\n' 'failed restart did not restart the previous service' >&2; exit 1; }
		done
		[[ -d "$good" ]] || { printf '%s\n' 'last working release was deleted after failed restarts' >&2; exit 1; }
		grep -qx 'KillMode=process' "$tmp/home/.config/systemd/user/ao-self-hosted.service"
		;;
	failed-first-install)
		printf '%s\n' '#!/bin/sh' \
			'echo "$*" >> "$TEST_SYSTEMCTL_LOG"' \
			'case "$2" in' \
			'  enable) : > "$TEST_SYSTEMCTL_ENABLED" ;;' \
			'  restart) exit 1 ;;' \
			'  disable) rm "$TEST_SYSTEMCTL_ENABLED" ;;' \
			'esac' > "$tmp/bin/systemctl"
		chmod +x "$tmp/bin/systemctl"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		result=0
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" \
			TEST_SYSTEMCTL_LOG="$tmp/systemctl.log" TEST_SYSTEMCTL_ENABLED="$tmp/unit-enabled" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || result=$?
		[[ "$result" != 0 ]] || { printf '%s\n' 'failed first restart unexpectedly succeeded' >&2; exit 1; }
		[[ ! -e "$tmp/host/current" && ! -L "$tmp/host/current" ]] || { printf '%s\n' 'failed first install left current active' >&2; exit 1; }
		[[ ! -e "$tmp/unit-enabled" ]] || { printf '%s\n' 'failed first install left the unit enabled' >&2; exit 1; }
		grep -Fqx -- '--user disable --now ao-self-hosted.service' "$tmp/systemctl.log" || { printf '%s\n' 'failed first install did not stop and disable the unit' >&2; exit 1; }
		;;
	slow-readiness)
		# A daemon still running startup migrations is alive but not yet ready;
		# the installer must wait for it instead of rolling back after 20s.
		printf '%s\n' '#!/bin/sh' 'if [ "$2" = restart ]; then echo restart >> "$TEST_SYSTEMCTL_LOG"; fi' > "$tmp/bin/systemctl"
		chmod +x "$tmp/bin/systemctl"
		rm "$tmp/bin/sleep"
		printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/sleep"
		chmod +x "$tmp/bin/sleep"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_AFTER_POLLS=40 TEST_AO_POLL_LOG="$tmp/polls.log" TEST_SYSTEMCTL_LOG="$tmp/restarts.log" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || { printf '%s\n' 'slow but alive daemon was rolled back' >&2; cat "$tmp/out" >&2; exit 1; }
		[[ "$(grep -c '^restart$' "$tmp/restarts.log")" == 1 ]] || { printf '%s\n' 'slow daemon was restarted' >&2; exit 1; }
		;;
	failed-readiness)
		# The unit reports inactive: the daemon exited, so waiting longer cannot help.
		printf '%s\n' '#!/bin/sh' 'if [ "$2" = restart ]; then echo restart >> "$TEST_SYSTEMCTL_LOG"; fi' 'if [ "$2" = is-active ]; then exit 3; fi' > "$tmp/bin/systemctl"
		chmod +x "$tmp/bin/systemctl"
		rm "$tmp/bin/sleep"
		printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/sleep"
		chmod +x "$tmp/bin/sleep"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/out" 2>&1
		good="$(readlink "$tmp/host/current")"
		result=0
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_FOR_TARGET="$good" TEST_SYSTEMCTL_LOG="$tmp/restarts.log" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || result=$?
		[[ "$result" != 0 ]] || { printf '%s\n' 'unready release unexpectedly succeeded' >&2; exit 1; }
		[[ "$(readlink "$tmp/host/current")" == "$good" ]] || { printf '%s\n' 'unready release left the new release active' >&2; exit 1; }
		[[ "$(grep -c '^restart$' "$tmp/restarts.log")" == 2 ]] || { printf '%s\n' 'unready release did not restart the previous service' >&2; exit 1; }
		;;
	desktop-upgrade|headless-upgrade|delayed-desktop-upgrade|unanswered-desktop-upgrade|failed-desktop-upgrade|crashed-desktop-upgrade|helpers-after-fallback|slow-desktop-migration|desktop-migration-still-live|stuck-fallback-daemon|stale-desktop-readiness|interrupted-desktop-upgrade|interrupted-before-app-claim|detached-desktop-start|desktop-ready-before-rollback|desktop-ready-during-rollback|desktop-ready-after-decision|desktop-open-upgrade|desktop-open-twice|desktop-open-swap-failed|desktop-open-selection-failed)
		export HOME="$tmp/home" AO_HOST_INSTALL_DIR="$tmp/host" AO_DATA_DIR="$tmp/data" AO_RUN_FILE="$tmp/run.json"
		export TEST_EVENTS="$tmp/events" TEST_STATUS="$tmp/status" TEST_UPGRADE_CASE="$1"
		export TEST_DAEMON_ALIVE="$tmp/daemon-alive"
		export TEST_OPEN_PROCESS="$tmp/open-process"
		export TEST_FALLBACK_BOOT="$tmp/fallback-boot" TEST_APP_RESUMED="$tmp/app-resumed"
		export TEST_LABEL_DISABLED="$tmp/label-disabled"
		export TEST_APP_CLAIMED="$tmp/app-claimed"
		export TEST_STALE_PUBLISHED="$tmp/stale-published" TEST_STALE_OBSERVED="$tmp/stale-observed" TEST_APP_CAN_EXIT="$tmp/app-can-exit"
		export TEST_READY_STATUS="$tmp/ready-status" TEST_RELEASE_LOCK="$tmp/release-lock"
		export TEST_MIGRATION_PID="$tmp/migration-pid" TEST_MIGRATION_DONE="$tmp/migration-done"
		mkdir -p "$HOME" "$AO_DATA_DIR"
		printf '%s\n' 'synthetic project' > "$AO_DATA_DIR/project"
		cat > "$tmp/bin/uname" <<'SH'
#!/bin/sh
case "$1" in -s) echo Darwin ;; -m) echo arm64 ;; esac
SH
		cat > "$tmp/pkg/resources/daemon/ao" <<'SH'
#!/bin/sh
case "$1" in
  host-update)
    if [ "$2" = prepare ] && [ "${3:-}" = --help ]; then printf '%s\n' '  --staged'; fi
    if [ "$2" = restore ]; then
      [ "$3" = --installer ] && [ ! -f "$TEST_DAEMON_ALIVE" ] && [ -n "$TEST_PRIOR_RELEASE" ] || exit 1
      ln -sfn "$TEST_PRIOR_RELEASE" "$AO_HOST_INSTALL_DIR/current" || exit 1
      printf '{"converted_database":"%s/converted.db"}\n' "$AO_DATA_DIR"
    fi ;;
  status)
    if [ -f "$TEST_STALE_PUBLISHED" ]; then
      if [ -f "$TEST_STALE_OBSERVED" ]; then
        printf '{"state":"stopped"}\n' > "$TEST_STATUS"
        rm "$TEST_STALE_PUBLISHED"
        : > "$TEST_APP_CAN_EXIT"
      else
        : > "$TEST_STALE_OBSERVED"
      fi
    fi
    if [ -f "$TEST_RELEASE_LOCK" ]; then
      /bin/cat "$TEST_READY_STATUS"
    else
      /bin/cat "$TEST_STATUS"
    fi ;;
  stop)
    if [ -n "${TEST_INSTALLED_APP:-}" ]; then
      echo daemon-stop >> "$TEST_EVENTS"
      rm "$TEST_DAEMON_ALIVE"
    fi
    printf '{"state":"stopped"}\n' > "$TEST_STATUS" ;;
esac
SH
		cat > "$tmp/bin/launchctl" <<'SH'
#!/bin/sh
case "$1" in
  bootout)
    [ -z "${TEST_INSTALLED_APP:-}" ] || echo service-bootout >> "$TEST_EVENTS"
    if [ -f "$TEST_DAEMON_ALIVE" ] && [ -f "$TEST_FALLBACK_BOOT" ]; then
      echo fallback-stop-requested >> "$TEST_EVENTS"
      if [ "$TEST_UPGRADE_CASE" != stuck-fallback-daemon ]; then
        rm "$TEST_DAEMON_ALIVE"
        printf '{"state":"stopped"}\n' > "$TEST_STATUS"
      fi
    fi
    [ ! -f "$AO_HOST_INSTALL_DIR/loaded" ] || rm "$AO_HOST_INSTALL_DIR/loaded" ;;
  print)
    [ -f "$AO_HOST_INSTALL_DIR/loaded" ] || exit 1
    if [ -s "$TEST_MIGRATION_PID" ] && [ -f "$TEST_FALLBACK_BOOT" ]; then
      printf '\tstate = running\n\tpid = %s\n' "$(/bin/cat "$TEST_MIGRATION_PID")"
    else
      printf '\tpid = 123\n'
    fi ;;
  enable)
    [ "$2" = gui/1000/dev.aoagents.self-hosted ] || exit 1
    [ ! -f "$TEST_LABEL_DISABLED" ] || rm "$TEST_LABEL_DISABLED" ;;
  bootstrap)
    [ ! -f "$TEST_LABEL_DISABLED" ] || { echo disabled-label >> "$TEST_EVENTS"; exit 1; }
    [ ! -f "$TEST_DAEMON_ALIVE" ] || { echo overlapping-service >> "$TEST_EVENTS"; exit 1; }
    [ "$(/bin/cat "$AO_DATA_DIR/project")" = 'synthetic project' ] || exit 1
    : > "$AO_HOST_INSTALL_DIR/loaded"
    current="$(readlink "$AO_HOST_INSTALL_DIR/current")"
    if [ -n "${TEST_PRIOR_RELEASE:-}" ] && [ "$current" != "$TEST_PRIOR_RELEASE" ] && [ "$TEST_UPGRADE_CASE" != headless-upgrade ]; then
      echo fallback-start >> "$TEST_EVENTS"
      : > "$TEST_FALLBACK_BOOT"
      case "$TEST_UPGRADE_CASE" in
        failed-desktop-upgrade|crashed-desktop-upgrade|helpers-after-fallback|stuck-fallback-daemon)
          [ "$TEST_UPGRADE_CASE" != failed-desktop-upgrade ] || : > "$TEST_LABEL_DISABLED"
          : > "$TEST_DAEMON_ALIVE"
          printf '{"state":"not ready"}\n' > "$TEST_STATUS"
          exit 0 ;;
        slow-desktop-migration|desktop-migration-still-live)
          : > "$TEST_DAEMON_ALIVE"
          printf '{"state":"stopped","dataDir":"%s"}\n' "$AO_DATA_DIR" > "$TEST_STATUS"
          printf '{"state":"ready","pid":%s,"executablePath":"%s/resources/daemon/ao"}\n' \
            "$(/bin/cat "$TEST_MIGRATION_PID")" "$current" > "$TEST_READY_STATUS"
          exit 0 ;;
        delayed-desktop-upgrade)
          for attempt in $(/usr/bin/seq 100); do
            [ ! -f "$TEST_APP_RESUMED" ] || break
            /bin/sleep 0.02
          done
          [ -f "$TEST_APP_RESUMED" ] || exit 1 ;;
      esac
    else
      echo service-start >> "$TEST_EVENTS"
    fi
    printf '{"state":"ready","pid":123,"executablePath":"%s/resources/daemon/ao"}\n' \
      "$current" > "$TEST_STATUS" ;;
esac
SH
		cat > "$tmp/bin/open" <<'SH'
#!/bin/sh
for arg; do
  case "$arg" in
    AO_APP_RUN_ID=*) app_run_id="${arg#*=}" ;;
    AO_KEEP_DAEMON=1) keep_daemon=1 ;;
    AO_DESKTOP_INSTALL_HANDOFF=*) handoff="${arg#*=}" ;;
  esac
done
printf '%s /usr/bin/open %s\n' "$$" "$*" > "$TEST_OPEN_PROCESS"
echo app-open >> "$TEST_EVENTS"
[ ! -f "$AO_HOST_INSTALL_DIR/loaded" ] || exit 2
[ "${keep_daemon:-}" = 1 ] || exit 2
case "$TEST_UPGRADE_CASE" in
  failed-desktop-upgrade|helpers-after-fallback|slow-desktop-migration|desktop-migration-still-live) exit 1 ;;
  unanswered-desktop-upgrade|interrupted-before-app-claim|stuck-fallback-daemon) exec /bin/sleep 30 ;;
  delayed-desktop-upgrade)
    while [ ! -f "$TEST_FALLBACK_BOOT" ]; do /bin/sleep 0.02; done
    [ "$(readlink "$handoff/daemon-starter")" = launch-agent ] || exit 2
    echo app-resumed >> "$TEST_EVENTS"
    : > "$TEST_APP_RESUMED"
    exec /bin/sleep 30 ;;
esac
if [ "$TEST_UPGRADE_CASE" = crashed-desktop-upgrade ]; then
  printf '{"state":"stale","pid":2147483647}\n' > "$TEST_STATUS"
  exit 1
fi
if [ "$TEST_UPGRADE_CASE" = detached-desktop-start ]; then
  : > "$TEST_DAEMON_ALIVE"
  echo app-daemon-start >> "$TEST_EVENTS"
  exit 0
fi
[ -z "${handoff:-}" ] || ln -s desktop "$handoff/daemon-starter" || exit 2
: > "$TEST_APP_CLAIMED"
[ "$TEST_UPGRADE_CASE" != interrupted-desktop-upgrade ] || exec /bin/sleep 30
[ "$TEST_UPGRADE_CASE" != stale-desktop-readiness ] || app_run_id=previous-app
printf '{"pid":234,"appRunId":"%s","owner":"persistent"}\n' "$app_run_id" > "$AO_RUN_FILE"
printf '{"state":"ready","pid":234,"runFile":"%s","executablePath":"%s/resources/daemon/ao"}\n' \
  "$AO_RUN_FILE" "$(readlink "$AO_HOST_INSTALL_DIR/current")" > "$TEST_READY_STATUS"
case "$TEST_UPGRADE_CASE" in
  desktop-ready-*)
    : > "$TEST_DAEMON_ALIVE"
    printf '{"state":"not_ready","pid":234}\n' > "$TEST_STATUS" ;;
  *) /bin/cat "$TEST_READY_STATUS" > "$TEST_STATUS" ;;
esac
echo app-daemon-start >> "$TEST_EVENTS"
if [ "$TEST_UPGRADE_CASE" = stale-desktop-readiness ]; then
  : > "$TEST_STALE_PUBLISHED"
  while [ ! -f "$TEST_APP_CAN_EXIT" ]; do /bin/sleep 0.02; done
  exit 1
fi
exec /bin/sleep 30
SH
		cat > "$tmp/bin/pgrep" <<'SH'
#!/usr/bin/env python3
import os, re, sys
from pathlib import Path

processes = []
host = Path(os.environ["AO_HOST_INSTALL_DIR"])
case = os.environ["TEST_UPGRADE_CASE"]
if os.environ.get("TEST_INSTALLED_APP"):
    processes.append(f'345 {os.environ["TEST_INSTALLED_APP"]}/Contents/MacOS/agent-orchestrator')
try:
    waiter = Path(os.environ["TEST_OPEN_PROCESS"]).read_text().strip()
    os.kill(int(waiter.split()[0]), 0)
    processes.append(waiter)
except (FileNotFoundError, IndexError, ProcessLookupError):
    pass
if Path(os.environ["TEST_DAEMON_ALIVE"]).is_file():
    if case == "detached-desktop-start":
        processes.append(f'234 {os.environ["TEST_BUNDLE"]}/Contents/Resources/daemon/ao daemon')
    else:
        owner = Path(os.environ["TEST_MIGRATION_PID"])
        pid = owner.read_text().strip() if owner.exists() else "234"
        processes.append(f"{pid} {host}/current/resources/daemon/ao daemon")

if case == "unanswered-desktop-upgrade" or (
    case == "detached-desktop-start" and Path(os.environ["TEST_DAEMON_ALIVE"]).exists()
) or (
    case in ("helpers-after-fallback", "stuck-fallback-daemon") and Path(os.environ["TEST_FALLBACK_BOOT"]).exists()
):
    processes.extend([
        f"456 {host}/current/resources/daemon/ao pty-host --socket test",
        f"457 {host}/current/resources/daemon/ao-chat-host --session test",
    ])

matches = [entry for entry in processes if re.search(sys.argv[2], entry.split(" ", 1)[1])]
for entry in matches:
    print(entry if sys.argv[1] == "-fl" else entry.split()[0])
sys.exit(not matches)
SH
		chmod +x "$tmp/bin/uname" "$tmp/bin/launchctl" "$tmp/bin/open" "$tmp/bin/pgrep"
		app="$tmp/Orchestrator.app"
		export TEST_BUNDLE="$app"
		mkdir -p "$app/Contents"
		cp -R "$tmp/pkg/resources" "$app/Contents/Resources"
		printf '{"state":"stopped"}\n' > "$TEST_STATUS"
		PATH="$tmp/bin" /bin/bash "$script" --app "$app" > "$tmp/out" 2>&1 || { cat "$tmp/out" >&2; exit 1; }
		prior="$(readlink "$AO_HOST_INSTALL_DIR/current")"
		export TEST_PRIOR_RELEASE="$prior"
		[[ -f "$AO_HOST_INSTALL_DIR/loaded" ]]
		: > "$TEST_EVENTS"
		args=(--app "$app" --upgrade)
		[[ "$1" == headless-upgrade ]] || args+=(--launch-app)
		if [[ "$1" == desktop-open-* ]]; then
			export TEST_STAGED_APP="$app" TEST_INSTALLED_APP="$tmp/installed/${app##*/}"
			mkdir -p "$TEST_INSTALLED_APP/Contents/MacOS"
			printf 'old\n' > "$TEST_INSTALLED_APP/old-build"
			printf 'new\n' > "$app/build-id"
			printf 'new\n' > "$app/Contents/Resources/daemon/build-id"
			: > "$TEST_DAEMON_ALIVE"
			if [[ "$1" == desktop-open-twice ]]; then
				printf '{"state":"ready","pid":123,"executablePath":"%s/current/resources/daemon/ao"}\n' "$AO_HOST_INSTALL_DIR" > "$TEST_STATUS"
			fi
			cp "$TEST_STATUS" "$tmp/prior-status"
			args=(--app "$app" --upgrade --replace-running-app "$TEST_INSTALLED_APP")
			TEST_SYSTEM_PYTHON="$(command -v python3)"
			export TEST_SYSTEM_PYTHON
			export TEST_TRANSACTION_STUB="$tmp/transaction" TEST_PRIOR_STATUS="$tmp/prior-status"
			mkdir "$TEST_TRANSACTION_STUB"
			cat > "$TEST_TRANSACTION_STUB/sitecustomize.py" <<'PY'
import ctypes, errno, os
from pathlib import Path
from types import SimpleNamespace

case = os.environ["TEST_UPGRADE_CASE"]
host = Path(os.environ["AO_HOST_INSTALL_DIR"])
replace = os.replace

def select(src, dst):
    if case == "desktop-open-selection-failed" and Path(src).name == "current-next":
        raise OSError(errno.EIO, os.strerror(errno.EIO))
    replace(src, dst)

def swap(bundle, installed, flags):
    bundle, installed = (Path(os.fsdecode(path)) for path in (bundle, installed))
    assert flags == 2 and (host / "loaded").is_file()
    assert Path(os.environ["TEST_DAEMON_ALIVE"]).is_file()
    assert Path(os.environ["TEST_STATUS"]).read_bytes() == Path(os.environ["TEST_PRIOR_STATUS"]).read_bytes()
    payload = host / "current" / "resources" / "daemon" / "build-id"
    assert payload.read_bytes() == (bundle / "build-id").read_bytes()
    with open(os.environ["TEST_EVENTS"], "a") as events:
        events.write("bundle-swap\n")
    if case == "desktop-open-swap-failed":
        ctypes.set_errno(errno.EIO)
        return -1
    saved = bundle.with_suffix(".previous")
    installed.rename(saved)
    bundle.rename(installed)
    saved.rename(bundle)
    return 0

os.replace = select
ctypes.CDLL = lambda *args, **kwargs: SimpleNamespace(renamex_np=swap)
PY
			rm "$tmp/bin/python3"
			cat > "$tmp/bin/python3" <<'SH'
#!/bin/sh
if [ "$1" = - ] && [ "${2:-}" = "$TEST_STAGED_APP" ] && [ "${3:-}" = "$TEST_INSTALLED_APP" ]; then
  PYTHONPATH="$TEST_TRANSACTION_STUB" exec "$TEST_SYSTEM_PYTHON" "$@"
fi
exec "$TEST_SYSTEM_PYTHON" "$@"
SH
			chmod +x "$tmp/bin/python3"
		fi
		result=0
		case "$1" in
			delayed-desktop-upgrade|unanswered-desktop-upgrade|failed-desktop-upgrade|crashed-desktop-upgrade|helpers-after-fallback|slow-desktop-migration|desktop-migration-still-live|stuck-fallback-daemon|interrupted-desktop-upgrade|desktop-ready-*)
				export BASH_ENV="$tmp/poll-clock"
				cat > "$BASH_ENV" <<'SH'
unset SECONDS
SECONDS=0
sleep() {
  SECONDS=$((SECONDS + 10))
  installer_polls=$((${installer_polls:-0} + 1))
  if [[ "$TEST_UPGRADE_CASE:$installer_polls" == desktop-ready-before-rollback:12 ||
        "$TEST_UPGRADE_CASE:$installer_polls" == desktop-ready-during-rollback:13 ]]; then
    : > "$TEST_RELEASE_LOCK"
  fi
  if [[ "$TEST_UPGRADE_CASE" == slow-desktop-migration && -f "$TEST_FALLBACK_BOOT" && ! -f "$TEST_RELEASE_LOCK" ]]; then
    migration_polls=$((${migration_polls:-0} + 1))
    if ((migration_polls == 15)); then : > "$TEST_RELEASE_LOCK"; fi
  fi
  /bin/sleep 0.05
}
SH
				;;
		esac
		if [[ "$1" == slow-desktop-migration || "$1" == desktop-migration-still-live ]]; then
			python3 - <<'PY' &
import fcntl, os, time
from pathlib import Path

with open(Path(os.environ["AO_DATA_DIR"]) / "daemon.lock", "w") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    lock.write(f"{os.getpid()}\n")
    lock.flush()
    Path(os.environ["TEST_MIGRATION_PID"]).write_text(f"{os.getpid()}\n")
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline and not Path(os.environ["TEST_MIGRATION_DONE"]).exists():
        time.sleep(.02)
PY
			migration_pid=$!
			for ((attempt = 1; attempt <= 100; attempt++)); do
				[[ ! -s "$TEST_MIGRATION_PID" ]] || break
				/bin/sleep 0.05
			done
			[[ "$(cat "$TEST_MIGRATION_PID")" == "$migration_pid" ]]
		fi
		if [[ "$1" == unanswered-desktop-upgrade ]]; then : > "$TEST_LABEL_DISABLED"; fi
		if [[ "$1" == interrupted-desktop-upgrade || "$1" == interrupted-before-app-claim ]]; then
			PATH="$tmp/bin" /bin/bash "$script" "${args[@]}" > "$tmp/out" 2>&1 &
			installer_pid=$!
			for ((attempt = 1; attempt <= 100; attempt++)); do
				if [[ -s "$TEST_EVENTS" && ( "$1" == interrupted-before-app-claim || -f "$TEST_APP_CLAIMED" ) ]]; then break; fi
				/bin/sleep 0.05
			done
			kill -TERM "$installer_pid"
			wait "$installer_pid" || result=$?
			[[ "$result" == 143 ]] || { cat "$tmp/out" >&2; exit 1; }
			if [[ "$1" == interrupted-before-app-claim ]]; then
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" == "$prior" ]]
				[[ "$(cat "$TEST_EVENTS")" == $'app-open\nservice-start' && -f "$AO_HOST_INSTALL_DIR/loaded" ]] || { cat "$tmp/out" >&2; exit 1; }
			else
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" != "$prior" ]]
				[[ "$(cat "$TEST_EVENTS")" == app-open && ! -f "$AO_HOST_INSTALL_DIR/loaded" ]] || { cat "$tmp/out" >&2; exit 1; }
			fi
		else
			PATH="$tmp/bin" /bin/bash "$script" "${args[@]}" > "$tmp/out" 2>&1 || result=$?
		fi
		if [[ -n "${migration_pid:-}" ]]; then
			: > "$TEST_MIGRATION_DONE"
			wait "$migration_pid"
		fi
		case "$1" in
			desktop-upgrade)
				[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
				[[ "$(cat "$TEST_EVENTS")" == $'app-open\napp-daemon-start' && ! -f "$AO_HOST_INSTALL_DIR/loaded" ]] ;;
			headless-upgrade)
				[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
				[[ "$(cat "$TEST_EVENTS")" == service-start && -f "$AO_HOST_INSTALL_DIR/loaded" ]] ;;
			delayed-desktop-upgrade|unanswered-desktop-upgrade)
				[[ "$result" == 0 && -f "$AO_HOST_INSTALL_DIR/loaded" ]] || { cat "$tmp/out" >&2; exit 1; }
				expected=$'app-open\nfallback-start'
				[[ "$1" != delayed-desktop-upgrade ]] || expected+=$'\napp-resumed'
				[[ "$(cat "$TEST_EVENTS")" == "$expected" ]] || { cat "$TEST_EVENTS" >&2; exit 1; }
				grep -q 'Check for a macOS prompt' "$tmp/out" ;;
			failed-desktop-upgrade|crashed-desktop-upgrade|helpers-after-fallback)
				[[ "$result" != 0 && "$(cat "$TEST_EVENTS")" == $'app-open\nfallback-start\nfallback-stop-requested\nservice-start' ]] || { cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" == "$prior" && -f "$AO_HOST_INSTALL_DIR/loaded" ]] ||
					{ cat "$tmp/out" >&2; exit 1; }
				grep -q '"state":"ready"' "$TEST_STATUS"
				grep -Fq "$prior/resources/daemon/ao" "$TEST_STATUS" ;;
			slow-desktop-migration)
				[[ "$result" == 0 && "$(cat "$TEST_EVENTS")" == $'app-open\nfallback-start' && -f "$TEST_RELEASE_LOCK" ]] ||
					{ cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
				grep -q 'still owns the data directory' "$tmp/out" ;;
			desktop-migration-still-live)
				[[ "$result" != 0 && "$(cat "$TEST_EVENTS")" == $'app-open\nfallback-start' && -f "$AO_HOST_INSTALL_DIR/loaded" ]] ||
					{ cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" != "$prior" ]]
				grep -q 'Leaving it in place while it holds the data directory lock' "$tmp/out" ;;
			stale-desktop-readiness)
				[[ "$result" != 0 && -f "$TEST_APP_CAN_EXIT" && "$(cat "$TEST_EVENTS")" == $'app-open\napp-daemon-start\nservice-start' ]] ||
					{ cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" == "$prior" && -f "$AO_HOST_INSTALL_DIR/loaded" ]] ;;
			stuck-fallback-daemon)
				[[ "$result" != 0 && "$(cat "$TEST_EVENTS")" == $'app-open\nfallback-start\nfallback-stop-requested' ]] ||
					{ cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" != "$prior" && -f "$TEST_DAEMON_ALIVE" ]] ;;
			detached-desktop-start)
				[[ "$result" != 0 && "$(cat "$TEST_EVENTS")" == $'app-open\napp-daemon-start' ]] ||
					{ printf '%s\n' 'Desktop rollback started a second daemon.' >&2; exit 1; }
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" != "$prior" && ! -f "$AO_HOST_INSTALL_DIR/loaded" ]] ;;
			desktop-open-upgrade|desktop-open-twice)
				[[ "$result" == 0 && "$(cat "$TEST_EVENTS")" == bundle-swap ]] ||
					{ cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
				first_staged="$(readlink "$AO_HOST_INSTALL_DIR/current")"
				[[ "$(cat "$TEST_INSTALLED_APP/build-id")" == new && -f "$app/old-build" ]]
				[[ "$(cat "$first_staged/resources/daemon/build-id")" == new ]]
				if [[ "$1" == desktop-open-twice ]]; then
					mkdir -p "$app/Contents"
					cp -R "$tmp/pkg/resources" "$app/Contents/Resources"
					printf 'newer\n' > "$app/build-id"
					printf 'newer\n' > "$app/Contents/Resources/daemon/build-id"
					PATH="$tmp/bin" /bin/bash "$script" "${args[@]}" > "$tmp/out" 2>&1 ||
						{ cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
					[[ "$(cat "$TEST_EVENTS")" == $'bundle-swap\nbundle-swap' ]]
					newest="$(readlink "$AO_HOST_INSTALL_DIR/current")"
					[[ "$newest" != "$first_staged" && "$(cat "$newest/resources/daemon/build-id")" == newer ]]
					[[ "$(cat "$TEST_INSTALLED_APP/build-id")" == newer ]]
				fi
				[[ -f "$AO_HOST_INSTALL_DIR/loaded" && -f "$TEST_DAEMON_ALIVE" ]]
				cmp "$tmp/prior-status" "$TEST_STATUS" ;;
			desktop-open-swap-failed|desktop-open-selection-failed)
				expected=""
				[[ "$1" != desktop-open-swap-failed ]] || expected='bundle-swap'
				[[ "$result" != 0 && "$(cat "$TEST_EVENTS")" == "$expected" ]] ||
					{ cat "$tmp/out" "$TEST_EVENTS" >&2; exit 1; }
				[[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" == "$prior" && -f "$AO_HOST_INSTALL_DIR/loaded" ]]
				[[ -f "$TEST_INSTALLED_APP/old-build" && -f "$app/build-id" && -f "$TEST_DAEMON_ALIVE" ]]
				cmp "$tmp/prior-status" "$TEST_STATUS"
				staged_releases=("$AO_HOST_INSTALL_DIR"/releases/*)
				[[ "${staged_releases[*]}" == "$prior" ]] ;;
			desktop-ready-*)
				if [[ "$1" == desktop-ready-after-decision ]]; then
					[[ "$result" == 1 ]] || { cat "$tmp/out" >&2; exit 1; }
					: > "$TEST_RELEASE_LOCK"
				else
					[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
				fi
				[[ -f "$TEST_RELEASE_LOCK" && -f "$TEST_DAEMON_ALIVE" && ! -f "$AO_HOST_INSTALL_DIR/loaded" ]]
				[[ "$(cat "$TEST_EVENTS")" == $'app-open\napp-daemon-start' ]]
				grep -Fq "$(readlink "$AO_HOST_INSTALL_DIR/current")/resources/daemon/ao" "$TEST_READY_STATUS" ||
					{ printf '%s\n' 'The selected release does not match the daemon that became ready.' >&2; cat "$tmp/out" >&2; exit 1; } ;;
		esac
		[[ "$(cat "$AO_DATA_DIR/project")" == 'synthetic project' ]]
		if compgen -G "$AO_HOST_INSTALL_DIR/.setup.*" >/dev/null; then
			printf '%s\n' 'Desktop installer left a handoff directory behind.' >&2
			exit 1
		fi
		[[ -x "$prior/resources/daemon/ao" ]]
		if [[ "$result" == 0 ]]; then [[ "$(readlink "$AO_HOST_INSTALL_DIR/current")" != "$prior" ]]; fi
		;;
	failed-mac-bootstrap|failed-mac-readiness|failed-mac-candidate-exec|legacy-mac-readiness|refused-mac-restore|unverified-mac-capability|unsupported-mac-lock|unsupported-mac-lock-success|unavailable-mac-lock)
		rm "$tmp/bin/uname"
		printf '%s\n' '#!/bin/sh' 'case "$1" in -s) echo Darwin ;; -m) echo arm64 ;; esac' > "$tmp/bin/uname"
		printf '%s\n' '#!/bin/sh' \
			'echo "$1" >> "$TEST_LAUNCHCTL_LOG"' \
			'if [ "$1" = bootstrap ] && [ -n "${TEST_LAUNCHCTL_FAIL_ONCE:-}" ] && [ ! -e "$TEST_LAUNCHCTL_FAIL_ONCE" ]; then' \
			'  if [ "${TEST_AO_REMOVE_CANDIDATE:-0}" = 1 ]; then' \
			'    release="$(readlink "$TEST_AO_HOST_ROOT/current")" || exit 1' \
			'    [ "$release" != "$TEST_AO_RESTORE_TARGET" ] || exit 1' \
			'    rm -- "$release/resources/daemon/ao" || exit 1' \
			'  fi' \
			'  : > "$TEST_LAUNCHCTL_FAIL_ONCE"; exit 1' \
			'fi' \
			'if [ "$1" = print ]; then' \
			'  if [ "${TEST_AO_REMOVE_CANDIDATE:-0}" = 1 ] && [ -f "$TEST_LAUNCHCTL_FAIL_ONCE" ] && [ "$(readlink "$TEST_AO_HOST_ROOT/current")" = "$TEST_AO_RESTORE_TARGET" ]; then' \
			'    printf "%s\n" "state = running" "pid = 4321"; exit 0' \
			'  fi' \
			'  exit 1' \
			'fi' > "$tmp/bin/launchctl"
		chmod +x "$tmp/bin/uname" "$tmp/bin/launchctl"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_AFTER_INSTALL=1 TEST_LAUNCHCTL_LOG="$tmp/initial-launch.log" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || { cat "$tmp/out" >&2; exit 1; }
		good="$(readlink "$tmp/host/current")"
		fail_once=""
		restore_target=""
		legacy_candidate=0
		refuse_restore=0
		unverified_capability=0
		prepare_refuse=0
		lock_unsupported=0
		upgrade_ready=0
		remove_candidate=0
		args=(--bundle "$bundle")
		plist="$tmp/home/Library/LaunchAgents/dev.aoagents.self-hosted.plist"
		if [[ "$1" == failed-mac-bootstrap ]]; then
			fail_once="$tmp/fail-once"
		else
			rm "$tmp/bin/sleep"
			printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/sleep"
			chmod +x "$tmp/bin/sleep"
			args+=(--upgrade)
			restore_target="$good"
			if [[ "$1" == failed-mac-candidate-exec ]]; then
				fail_once="$tmp/fail-once"
				remove_candidate=1
			fi
			if [[ "$1" == legacy-mac-readiness ]]; then legacy_candidate=1; fi
			if [[ "$1" == refused-mac-restore ]]; then refuse_restore=1; fi
			if [[ "$1" == unverified-mac-capability ]]; then unverified_capability=1; fi
			if [[ "$1" == unsupported-mac-lock* ]]; then lock_unsupported=1; fi
			if [[ "$1" == unsupported-mac-lock-success ]]; then upgrade_ready=1; fi
			if [[ "$1" == unavailable-mac-lock ]]; then prepare_refuse=1; fi
			python3 -c 'import plistlib, sys; d = plistlib.load(open(sys.argv[1], "rb")); d["EnvironmentVariables"] = {"CUSTOM": "1"}; plistlib.dump(d, open(sys.argv[1], "wb"))' "$plist"
		fi
		mkdir -p "$tmp/home/.ao/data"
		printf '%s\n' 'original database fixture' > "$tmp/home/.ao/data/ao.db"
		result=0
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_FOR_TARGET="$good" TEST_AO_RESTORE_TARGET="$restore_target" \
			TEST_AO_LEGACY_CANDIDATE="$legacy_candidate" TEST_AO_RESTORE_REFUSE="$refuse_restore" \
			TEST_AO_UNVERIFIED_CAPABILITY="$unverified_capability" TEST_AO_PREPARE_REFUSE="$prepare_refuse" \
			TEST_AO_LOCK_UNSUPPORTED="$lock_unsupported" \
			TEST_AO_READY_AFTER_INSTALL="$upgrade_ready" \
			TEST_AO_REMOVE_CANDIDATE="$remove_candidate" \
			TEST_LAUNCHCTL_LOG="$tmp/upgrade-launch.log" TEST_LAUNCHCTL_FAIL_ONCE="$fail_once" \
			/bin/bash "$script" "${args[@]}" > "$tmp/out" 2>&1 || result=$?
		if [[ "$1" != failed-mac-bootstrap ]]; then
			grep -q CUSTOM "$plist" || { printf '%s\n' 'Mac upgrade replaced the installed LaunchAgent' >&2; exit 1; }
		fi
		if [[ "$upgrade_ready" == 1 ]]; then
			[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
		else
			[[ "$result" != 0 ]] || { printf '%s\n' 'failed Mac upgrade unexpectedly succeeded' >&2; exit 1; }
		fi
		[[ "$(cat "$tmp/home/.ao/data/ao.db")" == 'original database fixture' ]]
		if [[ "$1" == unverified-mac-capability || "$1" == unavailable-mac-lock ]]; then
			[[ "$(readlink "$tmp/host/current")" == "$good" && ! -e "$tmp/upgrade-launch.log" ]]
			if [[ "$1" == unavailable-mac-lock ]]; then grep -q 'before verifying data directory lock support' "$tmp/out"; fi
		elif [[ "$1" == unsupported-mac-lock* ]]; then
			[[ "$(readlink "$tmp/host/current")" != "$good" && -x "$good/resources/daemon/ao" ]] ||
				{ printf '%s\n' 'Unsupported-lock upgrade changed back to the prior release.' >&2; exit 1; }
			[[ "$(grep -c '^bootstrap$' "$tmp/upgrade-launch.log")" == 1 ]]
			grep -Fq 'Automatic recovery is unavailable' "$tmp/out"
			if [[ "$upgrade_ready" == 0 ]]; then grep -Fq 'The upgraded release remains selected' "$tmp/out"; fi
		elif [[ "$1" == refused-mac-restore ]]; then
			[[ "$(readlink "$tmp/host/current")" != "$good" ]]
			[[ "$(grep -c '^bootstrap$' "$tmp/upgrade-launch.log")" == 1 ]]
		else
			[[ "$(readlink "$tmp/host/current")" == "$good" ]] || { printf '%s\n' 'failed Mac upgrade left the new release active' >&2; exit 1; }
			[[ -f "$tmp/upgrade-launch.log" ]] || { cat "$tmp/out" >&2; exit 1; }
			[[ "$(grep -c '^bootstrap$' "$tmp/upgrade-launch.log")" == 2 ]] || { printf '%s\n' 'failed Mac upgrade did not restart the previous agent' >&2; exit 1; }
			[[ "$(grep -c '^bootout$' "$tmp/upgrade-launch.log")" == 2 ]] || { printf '%s\n' 'failed Mac upgrade did not unload the failed agent' >&2; exit 1; }
			if [[ "$1" == failed-mac-candidate-exec ]]; then
				[[ "$(grep -c '^packaged-recovery$' "$tmp/upgrade-launch.log")" == 1 ]]
				grep -Fq 'The previous Orchestrator service is ready.' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			fi
		fi
		;;
	unsupported-mac-stop|unsupported-linux-stop)
		if [[ "$1" == unsupported-mac-stop ]]; then
			rm "$tmp/bin/uname"
			printf '%s\n' '#!/bin/sh' 'case "$1" in -s) echo Darwin ;; -m) echo arm64 ;; esac' > "$tmp/bin/uname"
			printf '%s\n' '#!/bin/sh' 'echo "$1" >> "$TEST_SERVICE_LOG"' 'if [ "$1" = print ]; then exit 1; fi' > "$tmp/bin/launchctl"
			chmod +x "$tmp/bin/uname" "$tmp/bin/launchctl"
			expected=bootstrap
		else
			printf '%s\n' '#!/bin/sh' 'echo "$2" >> "$TEST_SERVICE_LOG"' > "$tmp/bin/systemctl"
			chmod +x "$tmp/bin/systemctl"
			expected=restart
		fi
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_AFTER_INSTALL=1 TEST_SERVICE_LOG="$tmp/initial-service.log" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || { cat "$tmp/out" >&2; exit 1; }
		good="$(readlink "$tmp/host/current")"
		mkdir -p "$tmp/home/.ao/data"
		printf '%s\n' 'original database fixture' > "$tmp/home/.ao/data/ao.db"
		result=0
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_FOR_TARGET="$good" TEST_AO_LOCK_UNSUPPORTED=1 TEST_AO_STOP_FAIL=1 TEST_SERVICE_LOG="$tmp/service.log" \
			/bin/bash "$script" --bundle "$bundle" --upgrade > "$tmp/out" 2>&1 || result=$?
		[[ "$result" != 0 && "$(readlink "$tmp/host/current")" == "$good" ]]
		[[ "$(cat "$tmp/home/.ao/data/ao.db")" == 'original database fixture' ]]
		grep -Fq 'Could not stop the running AO daemon' "$tmp/out"
		[[ "$(grep -c "^$expected\$" "$tmp/service.log")" == 1 ]] ||
			{ printf '%s\n' 'Pre-switch failure left the prior service stopped.' >&2; exit 1; }
		;;
	slow-mac-readiness)
		rm "$tmp/bin/uname" "$tmp/bin/sleep"
		printf '%s\n' '#!/bin/sh' 'case "$1" in -s) echo Darwin ;; -m) echo arm64 ;; esac' > "$tmp/bin/uname"
		printf '%s\n' '#!/bin/sh' 'echo "$1" >> "$TEST_LAUNCHCTL_LOG"' \
			'if [ "$1" = print ]; then printf "\tstate = running\n\tpid = 42\n"; fi' > "$tmp/bin/launchctl"
		printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/sleep"
		chmod +x "$tmp/bin/uname" "$tmp/bin/launchctl" "$tmp/bin/sleep"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_AFTER_POLLS=40 TEST_AO_POLL_LOG="$tmp/polls.log" TEST_LAUNCHCTL_LOG="$tmp/launch.log" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || { printf '%s\n' 'slow but alive Mac daemon was rolled back' >&2; cat "$tmp/out" >&2; exit 1; }
		[[ "$(grep -c '^bootstrap$' "$tmp/launch.log")" == 1 ]] || { printf '%s\n' 'slow Mac daemon was restarted' >&2; exit 1; }
		[[ -L "$tmp/host/current" ]] || { printf '%s\n' 'slow Mac install left no current release' >&2; exit 1; }
		;;
	failed-mac-first)
		rm "$tmp/bin/uname"
		printf '%s\n' '#!/bin/sh' 'case "$1" in -s) echo Darwin ;; -m) echo arm64 ;; esac' > "$tmp/bin/uname"
		printf '%s\n' '#!/bin/sh' 'echo "$1" >> "$TEST_LAUNCHCTL_LOG"' 'if [ "$1" = bootstrap ]; then exit 1; fi' > "$tmp/bin/launchctl"
		chmod +x "$tmp/bin/uname" "$tmp/bin/launchctl"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		result=0
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_LAUNCHCTL_LOG="$tmp/launch.log" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || result=$?
		[[ "$result" != 0 ]] || { printf '%s\n' 'failed first Mac install unexpectedly succeeded' >&2; exit 1; }
		[[ ! -e "$tmp/host/current" && ! -L "$tmp/host/current" ]] || { printf '%s\n' 'failed first Mac install left current active' >&2; exit 1; }
		[[ ! -e "$tmp/home/Library/LaunchAgents/dev.aoagents.self-hosted.plist" ]] || { printf '%s\n' 'failed first Mac install left a login agent' >&2; exit 1; }
		[[ "$(grep -c '^bootout$' "$tmp/launch.log")" == 2 ]] || { printf '%s\n' 'failed first Mac install did not unload the failed agent' >&2; exit 1; }
		;;
	mac-stop)
		# Upgrades stop any daemon the LaunchAgent did not start before the new one
		# boots, and launchd restarts only crashes so `ao stop` sticks.
		rm "$tmp/bin/uname"
		printf '%s\n' '#!/bin/sh' 'case "$1" in -s) echo Darwin ;; -m) echo arm64 ;; esac' > "$tmp/bin/uname"
		printf '%s\n' '#!/bin/sh' 'echo "$1" >> "$TEST_LAUNCHCTL_LOG"' > "$tmp/bin/launchctl"
		chmod +x "$tmp/bin/uname" "$tmp/bin/launchctl"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_AFTER_INSTALL=1 TEST_LAUNCHCTL_LOG="$tmp/launch.log" \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || { cat "$tmp/out" >&2; exit 1; }
		[[ "$(tr '\n' ' ' < "$tmp/launch.log")" == 'bootout enable stop bootstrap ' ]] || { printf '%s\n' 'daemon not stopped between bootout and bootstrap' >&2; cat "$tmp/launch.log" >&2; exit 1; }
		python3 -c 'import plistlib,sys; assert plistlib.load(open(sys.argv[1],"rb"))["KeepAlive"] == {"SuccessfulExit": False}' \
			"$tmp/home/Library/LaunchAgents/dev.aoagents.self-hosted.plist" || { printf '%s\n' 'KeepAlive restarts clean exits' >&2; exit 1; }
		good="$(readlink "$tmp/host/current")"
		result=0
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_HOST_ROOT="$tmp/host" \
			TEST_AO_READY_AFTER_INSTALL=1 TEST_LAUNCHCTL_LOG="$tmp/fail.log" TEST_AO_STOP_FAIL=1 \
			/bin/bash "$script" --bundle "$bundle" > "$tmp/out" 2>&1 || result=$?
		[[ "$result" != 0 ]] || { printf '%s\n' 'upgrade succeeded although the old daemon kept running' >&2; exit 1; }
		[[ "$(readlink "$tmp/host/current")" == "$good" ]] || { printf '%s\n' 'failed stop left the new release active' >&2; exit 1; }
		grep -q 'Could not stop the running AO daemon' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		;;
	relative-current)
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		for attempt in 1 2; do
			env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/out" 2>&1
			if [[ "$attempt" == 1 ]]; then
				good="$(readlink "$tmp/host/current")"
				ln -sfn "releases/${good##*/}" "$tmp/host/current"
			fi
		done
		[[ -d "$good" ]] || { printf '%s\n' 'relative current target was deleted' >&2; exit 1; }
		second="$(readlink "$tmp/host/current")"
		ln -sfn "./releases/${second##*/}" "$tmp/host/current"
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/out" 2>&1
		[[ -d "$second" ]] || { printf '%s\n' 'unknown current target was deleted' >&2; exit 1; }
		;;
	concurrent)
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		block="$tmp/block"
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_BLOCK_FILE="$block" \
			/bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/first.out" 2>&1 &
		first_pid=$!
		for attempt in {1..100}; do
			[[ -e "$block.ready" ]] && break
			/bin/sleep 0.05
		done
		if [[ ! -e "$block.ready" ]]; then
			: > "$block.go"
			wait "$first_pid" || true
			cat "$tmp/first.out" >&2
			printf '%s\n' 'first installer did not reach status' >&2; exit 1
		fi
		second_status=0
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" \
			/bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/second.out" 2>&1 || second_status=$?
		lock_held=false
		[[ -f "$tmp/host/.install.lock" ]] && lock_held=true
		: > "$block.go"
		wait "$first_pid"
		"$lock_held" || { printf '%s\n' 'second installer removed the first installer lock' >&2; exit 1; }
		[[ "$second_status" -ne 0 ]] || { printf '%s\n' 'concurrent installer was accepted' >&2; exit 1; }
		grep -q 'Install lock is held' "$tmp/second.out" || { cat "$tmp/second.out" >&2; exit 1; }
		[[ -d "$(readlink "$tmp/host/current")" ]]
		releases=("$tmp/host/releases"/*)
		[[ ${#releases[@]} -eq 1 ]]
		;;
	interrupted)
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/first.out" 2>&1
		original="$(readlink "$tmp/host/current")"
		mkdir -p "$tmp/user-data"
		printf '%s\n' 'keep me' > "$tmp/user-data/keep.txt"
		block="$tmp/block"
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_BLOCK_FILE="$block" \
			/bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/interrupted.out" 2>&1 &
		installer_pid=$!
		for attempt in {1..100}; do
			[[ -e "$block.ready" ]] && break
			/bin/sleep 0.05
		done
		if [[ ! -e "$block.ready" ]]; then
			: > "$block.go"
			wait "$installer_pid" || true
			cat "$tmp/interrupted.out" >&2
			printf '%s\n' 'installer did not reach locked status' >&2; exit 1
		fi
		kill -KILL "$installer_pid"
		wait "$installer_pid" 2>/dev/null || true
		blocked_status=0
		env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/blocked-retry.out" 2>&1 || blocked_status=$?
		[[ "$blocked_status" -ne 0 ]] || { printf '%s\n' 'retry entered while the interrupted installer child was active' >&2; exit 1; }
		grep -q 'Install lock is held' "$tmp/blocked-retry.out" || { cat "$tmp/blocked-retry.out" >&2; exit 1; }
		: > "$block.go"
		recovered=false
		for attempt in {1..100}; do
			if env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" /bin/bash "$script" --bundle "$bundle" --install-only > "$tmp/retry.out" 2>&1; then
				recovered=true
				break
			fi
			/bin/sleep 0.05
		done
		"$recovered" || { cat "$tmp/retry.out" >&2; exit 1; }
		[[ -f "$tmp/host/.install.lock" && -d "$original" && -d "$(readlink "$tmp/host/current")" ]]
		[[ "$(cat "$tmp/user-data/keep.txt")" == 'keep me' ]]
		;;
	piped)
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		/bin/cat "$script" | env PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" \
			/bin/bash -s -- --bundle "$bundle" --install-only > "$tmp/out" 2>&1
		[[ -d "$(readlink "$tmp/host/current")" ]]
		;;
	tunnel-pairing|tunnel-pairing-code|tunnel-pairing-legacy|tunnel-unavailable|tunnel-linked)
		printf '%s\n' '#!/bin/sh' 'exit 0' > "$tmp/bin/systemctl"
		chmod +x "$tmp/bin/systemctl"
		COPYFILE_DISABLE=1 tar -czf "$bundle" -C "$tmp/pkg" resources
		mode=1
		[[ "$1" == tunnel-unavailable ]] && mode=unavailable
		[[ "$1" == tunnel-linked ]] && mode=linked
		[[ "$1" == tunnel-pairing-code || "$1" == tunnel-pairing-legacy ]] && mode=code
		legacy=""
		[[ "$1" == tunnel-pairing-legacy ]] && legacy=1
		result=0
		# A release-repo override must outlive the install: the service's
		# in-place updates (hostupdate) read it from the daemon's environment.
		release_repo_env=()
		[[ "$1" == tunnel-pairing ]] && release_repo_env=(AO_RELEASE_REPO=someone/ao-fork)
		env HOME="$tmp/home" PATH="$tmp/bin" AO_HOST_INSTALL_DIR="$tmp/host" TEST_AO_LEGACY="$legacy" ${release_repo_env[@]+"${release_repo_env[@]}"} \
			TEST_AO_HOST_ROOT="$tmp/host" TEST_AO_READY_AFTER_INSTALL=1 TEST_AO_TUNNEL_PAIRING="$mode" \
			/bin/bash "$script" --bundle "$bundle" --tunnel > "$tmp/out" 2>&1 || result=$?
		if [[ "$1" == tunnel-pairing ]]; then
			[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
			grep -q '^Address: https://example.trycloudflare.com:443$' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			awk '/^Address: https:\/\/example.trycloudflare.com:443$/ { address = NR } /^Password: test-secret$/ { password = NR } END { exit !(address && password > address + 1) }' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			grep -q 'On your laptop: Settings → Remote hosts → Add host' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			grep -q 'The host is not linked to an Orchestrator account. To link it, run: .* remote on$' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			TEST_SERVICE_PATH_CAPTURE="$tmp/service-path" "$tmp/host/run-daemon.sh"
			[[ ":$(<"$tmp/service-path"):" == *":$tmp/host/current/resources/acp-runtime/node/bin:"* ]] || {
				printf '%s\n' 'daemon service PATH omits bundled Node' >&2; exit 1;
			}
			# The bundled Node is a fallback: the user's own node must win, since
			# this hardened-runtime build refuses native addons (rolldown, esbuild)
			# signed by another team, breaking npm builds run inside agent sessions.
			[[ "$(<"$tmp/service-path")" == *":$tmp/bin:$tmp/host/current/resources/acp-runtime/node/bin" ]] || {
				printf 'daemon service PATH puts bundled Node ahead of the user PATH: %s\n' "$(<"$tmp/service-path")" >&2; exit 1;
			}
			grep -qx 'export AO_RELEASE_REPO=someone/ao-fork' "$tmp/host/run-daemon.sh" || {
				printf '%s\n' 'daemon service drops AO_RELEASE_REPO' >&2; cat "$tmp/host/run-daemon.sh" >&2; exit 1;
			}
		elif [[ "$1" == tunnel-pairing-code ]]; then
			# A release with pairing codes shows a code, not the password.
			[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
			awk '/^Address: https:\/\/example.trycloudflare.com:443$/ { address = NR } /^Pairing code: fresh-code$/ { code = NR } END { exit !(address && code > address + 1) }' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			grep -q 'For another, run: .* remote pair$' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			! grep -q 'stale-code\|^Password' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		elif [[ "$1" == tunnel-pairing-legacy ]]; then
			[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
			grep -q 'To link it, run: .* remote-host link$' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			grep -q '^Pairing code: fresh-code$' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			grep -q 'For another, run: .* remote-host pair$' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		elif [[ "$1" == tunnel-linked ]]; then
			[[ "$result" == 0 ]] || { cat "$tmp/out" >&2; exit 1; }
			grep -q '^Address: https://h-test.useao.dev:443$' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			! grep -q 'Password\|To link it' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		else
			[[ "$result" != 0 ]] || { cat "$tmp/out" >&2; exit 1; }
			grep -q 'Tunnel address is not ready' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
			! grep -q 'Pair this host' "$tmp/out" || { cat "$tmp/out" >&2; exit 1; }
		fi
		;;
	app)
		# --app installs from a built .app and repoints both CLI links at it,
		# replacing a symlinked ~/.local/bin/ao but never a user's regular file.
		mkdir -p "$tmp/AO.app/Contents" "$tmp/home/.ao/bin" "$tmp/home/.local/bin"
		cp -R "$tmp/pkg/resources" "$tmp/AO.app/Contents/Resources"
		: > "$tmp/home/.ao/bin/ao"
		ln -s /elsewhere/ao "$tmp/home/.local/bin/ao"
		env HOME="$tmp/home" PATH="$tmp/bin" /bin/bash "$script" --app "$tmp/AO.app" --install-only > "$tmp/out" 2>&1 || { cat "$tmp/out" >&2; exit 1; }
		target="$tmp/home/.ao/host/current/resources/daemon/ao"
		[[ -x "$target" ]] || { printf '%s\n' 'daemon not installed from app' >&2; exit 1; }
		[[ "$(readlink "$tmp/home/.ao/bin/ao")" == "$target" && "$(readlink "$tmp/home/.local/bin/ao")" == "$target" ]] || {
			printf '%s\n' 'CLI links not repointed at the host daemon' >&2; exit 1;
		}
		rm "$tmp/home/.local/bin/ao" && : > "$tmp/home/.local/bin/ao"
		env HOME="$tmp/home" PATH="$tmp/bin" /bin/bash "$script" --app "$tmp/AO.app" --install-only > "$tmp/out" 2>&1
		[[ -f "$tmp/home/.local/bin/ao" && ! -L "$tmp/home/.local/bin/ao" ]] || { printf '%s\n' 'replaced a regular ~/.local/bin/ao' >&2; exit 1; }
		if env HOME="$tmp/home" PATH="$tmp/bin" /bin/bash "$script" --app "$tmp/AO.app" --nightly > "$tmp/out" 2>&1; then
			printf '%s\n' '--app with --nightly was accepted' >&2; exit 1
		fi
		;;
	*) printf 'Usage: %s {app|release-channels|bootstrap-nightly|release-arm64|bootstrap-arch|bootstrap-dnf|no-systemd|inactive-systemd|prune|symlinked-home|failed-restarts|failed-first-install|failed-readiness|failed-mac-bootstrap|failed-mac-readiness|failed-mac-first|relative-current|concurrent|interrupted|piped|tunnel-pairing|tunnel-pairing-code|tunnel-pairing-legacy|tunnel-unavailable|tunnel-linked}\n' "$0" >&2; exit 2 ;;
esac
printf 'PASS %s\n' "$1"
