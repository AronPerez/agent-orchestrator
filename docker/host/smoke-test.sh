#!/usr/bin/env bash
# Starts a built host image on a throwaway volume and checks what a release
# image must do. fork-image.yml runs it before it pushes anything.
set -euo pipefail

[[ $# == 3 ]] || { printf '%s\n' 'Usage: smoke-test.sh IMAGE VERSION RELEASE_COMMIT' >&2; exit 2; }
image="$1"
version="$2"
commit="$3"
name="ao-host-smoke-$$"
labels=()
[[ -z "${AO_SESSION_ID:-}" ]] || labels=(--label "ao.session=$AO_SESSION_ID")

cleanup() {
	status=$?
	((status == 0)) || docker logs --tail 40 "$name" >&2 || true
	docker rm -f "$name" >/dev/null 2>&1 || true
	docker volume rm "$name" "$name-bare" >/dev/null 2>&1 || true
	exit "$status"
}
trap cleanup EXIT

fail() { printf 'smoke test: %s\n' "$1" >&2; exit 1; }
start_host() { docker run -d --name "$name" ${labels[@]+"${labels[@]}"} -v "$name:/data" "$image" >/dev/null; }

wait_healthy() {
	local state=""
	for _ in $(seq 90); do
		state="$(docker inspect -f '{{.State.Status}}/{{.State.Health.Status}}' "$name")"
		case "$state" in
			running/healthy) printf 'healthy %s\n' "$1"; return ;;
			exited/*) break ;;
		esac
		sleep 2
	done
	fail "not healthy $1 ($state)"
}

start_host
wait_healthy "on a new volume"

reported="$(docker exec "$name" ao version)"
printf 'ao version: %s\n' "$reported"
[[ "$reported" == "$version commit ${commit:0:12} "* ]] || fail "expected $version at ${commit:0:12}"
[[ "$(docker exec "$name" id -u)" == 1000 ]] || fail "the daemon does not run as uid 1000"
docker exec "$name" test -f /data/telemetry_opt_out || fail "telemetry is not opted out"
# The host package carries its own tmux and node; both must run on this base.
docker exec "$name" sh -c 'tmux=/opt/ao/resources/tmux/bin/tmux
	"$tmux" -L smoke new-session -d "sleep 30" && "$tmux" -L smoke has-session && "$tmux" -L smoke kill-server' \
	|| fail "the bundled tmux cannot start a session"
docker exec "$name" /opt/ao/resources/acp-runtime/node/bin/node --version >/dev/null || fail "the bundled node does not run"

docker kill "$name" >/dev/null
docker start "$name" >/dev/null
wait_healthy "after a kill"

docker stop "$name" >/dev/null
[[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" == 0 ]] || fail "docker stop did not exit 0"
docker start "$name" >/dev/null
wait_healthy "after a stop"

docker rm -f "$name" >/dev/null
start_host
wait_healthy "in a new container on the old volume"

# A bind mount starts empty; Docker does not fill it from the image.
bare="type=volume,src=$name-bare,dst=/data,volume-nocopy"
docker run --rm --user 0 --entrypoint chown --mount "$bare" "$image" 1000:1000 /data
docker run --rm ${labels[@]+"${labels[@]}"} --mount "$bare" "$image" sh -c 'touch "$HOME/writable"' \
	|| fail "HOME is not writable on an empty data directory"
printf 'HOME is writable on an empty data directory\n'
