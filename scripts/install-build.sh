#!/usr/bin/env bash
set -euo pipefail

remote=0
launch=1
for arg in "$@"; do
  case "$arg" in
    --remote) remote=1 ;;
    --no-launch) launch=0 ;;
    -h|--help)
      cat <<'EOF'
Usage: scripts/install-build.sh [--remote] [--no-launch]

Refresh Go and frontend dependencies, then build and install AO on this Mac.
  --remote     Also install the bundled daemon as a service and enable LAN access.
  --no-launch  Leave the desktop app closed after installation.

If the app already launches its daemon from ~/.ao/host, that daemon is upgraded too.
EOF
      exit 0 ;;
    *) echo "Unknown option: $arg (try --help)" >&2; exit 2 ;;
  esac
done

[[ "$(uname -s)" == Darwin ]] || { echo "The desktop installer requires macOS." >&2; exit 1; }
unset CDPATH
cd "$(dirname "${BASH_SOURCE[0]}")/.."

export NVM_DIR="${NVM_DIR:-$HOME/.nvm}"
nvm_sh="$NVM_DIR/nvm.sh"
if [[ ! -s "$nvm_sh" ]] && nvm_prefix="$(brew --prefix nvm 2>/dev/null)"; then
  nvm_sh="$nvm_prefix/nvm.sh"
fi
if [[ ! -s "$nvm_sh" ]]; then
  echo "Cannot find nvm.sh. Install nvm or set NVM_DIR to its directory." >&2
  exit 1
fi

run_step() {
  printf '==> %s\n' "$*"
  "$@"
}

run_step go work use ./backend
run_step go work sync
run_step go work vendor

cd frontend
# shellcheck disable=SC1090
. "$nvm_sh" --no-use
run_step nvm use
run_step npm ci
cd ..

set --
if [[ "$remote" == 0 ]]; then set -- --upgrade-daemon; fi
if [[ "$launch" == 0 ]]; then set -- "$@" --no-launch; fi
exec ./scripts/install-desktop-app.sh "$@"
