#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "${script_dir}/.." && pwd)"
backend_dir="${repo_root}/backend"
build_dir="${XDG_CACHE_HOME:-${HOME}/.cache}/aoagents/agent-orchestrator/bin"

source_paths=()
if [[ ! -r "${script_dir}/build-identity-paths.txt" ]]; then
  printf 'Cannot read build identity source list: %s\n' "${script_dir}/build-identity-paths.txt" >&2
  exit 1
fi
while IFS= read -r source_path || [[ -n "${source_path}" ]]; do
  source_path="${source_path%$'\r'}"
  [[ -z "${source_path}" ]] || source_paths+=("${source_path}")
done < "${script_dir}/build-identity-paths.txt"
if [[ ${#source_paths[@]} -eq 0 ]]; then
  printf 'Build identity source list is empty: %s\n' "${script_dir}/build-identity-paths.txt" >&2
  exit 1
fi

can_write_dir() {
  local dir="$1"

  [[ -n "${dir}" ]] || return 1
  # Never install into a macOS .app bundle, even though it is writable. On a
  # machine with the desktop app installed, `ao` resolves to the app's BUNDLED
  # daemon — it is on PATH ahead of everything else in an AO worker session and
  # in a plain login shell alike — so select_install_dir would otherwise pick
  # that directory and install_file would replace the app's own daemon with a
  # symlink. That breaks the bundle's code signature, and macOS then SIGKILLs
  # the app on its next launch (OS_REASON_CODESIGNING). The only reason this has
  # not already happened is that install-desktop-app.sh copies the fresh bundle
  # in AFTER running `ao-svc reload`, overwriting the damage by luck of ordering.
  [[ "${dir}" == *.app/* ]] && return 1
  mkdir -p "${dir}"
  [[ -d "${dir}" && -w "${dir}" ]]
}

resolve_ao() {
  local resolved

  resolved="$(command -v ao || true)"
  if [[ -z "${resolved}" && -n "${goexe:-}" ]]; then
    resolved="$(command -v "ao${goexe}" || true)"
  fi

  printf '%s\n' "${resolved}"
}

absolute_path() {
  local path="$1"

  printf '%s/%s\n' "$(cd "$(dirname "${path}")" && pwd -P)" "$(basename "${path}")"
}

install_file() {
  local source_path="$1"
  local target_path="$2"

  if ln -sfn "${source_path}" "${target_path}" 2>/dev/null; then
    printf 'Linked %s\n' "${target_path}"
  else
    rm -f "${target_path}"
    cp "${source_path}" "${target_path}"
    chmod +x "${target_path}"
    printf 'Installed %s\n' "${target_path}"
  fi
}

select_install_dir() {
  local gopath
  local existing_path
  local dir
  local candidate
  local -a path_entries
  gopath="$(go env GOPATH)"
  existing_path="$(resolve_ao)"

  if [[ -n "${existing_path}" && "${existing_path}" = /* ]] && can_write_dir "$(dirname "${existing_path}")"; then
    dirname "${existing_path}"
    return 0
  fi

  local candidates=(
    "${gopath}/bin"
    "/usr/local/bin"
    "/opt/homebrew/bin"
    "${HOME}/.local/bin"
  )

  IFS=':' read -r -a path_entries <<< "${PATH:-}"
  for dir in "${path_entries[@]}"; do
    for candidate in "${candidates[@]}"; do
      if [[ "${dir}" == "${candidate}" ]] && can_write_dir "${dir}"; then
        printf '%s\n' "${dir}"
        return 0
      fi
    done
  done

  for dir in "${path_entries[@]}"; do
    if [[ "${dir}" = /* ]] && can_write_dir "${dir}"; then
      printf '%s\n' "${dir}"
      return 0
    fi
  done

  return 1
}

command -v go >/dev/null
goexe="$(go env GOEXE)"
binary_name="ao${goexe}"
binary_path="${build_dir}/${binary_name}"

mkdir -p "${build_dir}"

# Regenerate the browser bundle the daemon embeds and serves at its own origin,
# so an `ao` installed from source has the web UI too. Skipped when frontend deps
# are absent — go:embed still resolves against the tracked .gitkeep, and the
# daemon then answers UI requests with a 503 that says the bundle was not built.
frontend_dir="${repo_root}/frontend"
webui_bundle="${backend_dir}/internal/httpd/webui/bundle"

# node_modules existing is not the same as node_modules being CURRENT. A checkout
# whose deps were installed before a dependency was added leaves vite resolvable
# and the new import unresolvable, and the vite build then fails the whole daemon
# build with a bare "Rolldown failed to resolve import" — which reads like a code
# bug, not a stale install. npm records what it actually installed in
# node_modules/.package-lock.json, so compare that against the committed lockfile
# and reinstall only when it is behind. No-op cost on a current tree: one stat.
# The renderer build compiles packages/product-ui from source (see the alias in
# vite.renderer.config.ts), so that package's deps have to be current too.
ensure_node_modules() {
  local pkg_dir="$1"
  local lock="${pkg_dir}/package-lock.json"
  local installed="${pkg_dir}/node_modules/.package-lock.json"

  [[ -f "${lock}" ]] || return 0
  [[ ! -f "${installed}" || "${lock}" -nt "${installed}" ]] || return 0

  printf 'Installing %s deps (node_modules is behind package-lock.json)…\n' "${pkg_dir}" >&2
  (cd "${pkg_dir}" && npm ci --no-audit --no-fund)
}

if [[ -x "${frontend_dir}/node_modules/.bin/vite" ]]; then
  # A failed vite build must not leave the tree dirty. Only .gitkeep is tracked
  # here (the bundle itself is gitignored), so deleting it and exiting early
  # makes git report a modified tree — and the NEXT build then stamps itself
  # "-dirty" for a reason that has nothing to do with its own source. Restore it
  # however this shell exits.
  restore_gitkeep() { mkdir -p "${webui_bundle}" && : > "${webui_bundle}/.gitkeep"; }
  trap restore_gitkeep EXIT

  ensure_node_modules "${repo_root}/packages/product-ui"
  ensure_node_modules "${frontend_dir}"

  rm -rf "${webui_bundle}"
  (cd "${frontend_dir}" && VITE_AO_WEB=1 ./node_modules/.bin/vite build \
    --config vite.renderer.config.ts --outDir "${webui_bundle}" --emptyOutDir)
  restore_gitkeep
  # go:embed is satisfied by .gitkeep alone, so an empty bundle would still
  # compile and install a daemon whose UI answers 503. Fail here instead.
  if [[ ! -f "${webui_bundle}/index.html" ]]; then
    printf 'Web UI bundle missing: %s/index.html does not exist after the vite build.\n' "${webui_bundle}" >&2
    printf 'The daemon would install with no UI (503 on every page request).\n' >&2
    exit 1
  fi
else
  # Name the consequence, not just the skip: "Skipping" alone reads as an
  # optimisation, and the resulting daemon looks fine until someone opens it in a
  # browser. Mirrors the wording of the 503 the daemon itself will serve.
  printf 'Skipping the web UI bundle: %s/node_modules is missing.\n' "${frontend_dir}" >&2
  printf '  This daemon will answer every web UI request with 503 "web UI bundle was not built into this daemon".\n' >&2
  printf '  Run (cd %s && npm install) and rebuild if you want the browser UI.\n' "${frontend_dir}" >&2
fi

# Link-time build stamp. Go's own VCS stamping is silently absent when the build
# runs inside a linked git worktree — even with -buildvcs=true, which exits 0 and
# stamps nothing — and every AO agent session builds from one. `git rev-parse`
# works there, so ask git directly.
#
# DO NOT "simplify" this back to -buildvcs. It is a silent no-op in a worktree:
# the build succeeds, the daemon ships, and /healthz reports source "unknown"
# forever. That is how the app-bundled daemon came to have no build identity.
build_stamp=""
package_file="frontend/package.json"
version_patch=$'^diff [^\n]*\nindex [^\n]*\n--- [^\n]*\n\\+\\+\\+ [^\n]*\n@@ -[0-9]+ \\+[0-9]+ @@[^\n]*\n-\t"version": "[^"\n]*",\n\\+\t"version": "[^"\n]*",$'

source_changes() {
  git -C "${repo_root}" status --porcelain --untracked-files=no --ignore-submodules=untracked -- "$@" &&
    git -C "${repo_root}" status --porcelain --untracked-files=normal --ignore-submodules=untracked -- "${source_paths[@]}" "$@"
}

# Release workflows write their version into the tracked package.json before they build.
only_version_written() {
  local patch
  git -C "${repo_root}" diff --cached --quiet -- "${package_file}" || return 1
  patch="$(git -C "${repo_root}" diff --no-ext-diff --no-textconv --no-color -U0 HEAD -- "${package_file}")" || return 1
  [[ "${patch}" =~ ${version_patch} ]]
}

if git_rev="$(git -C "${repo_root}" rev-parse HEAD 2>/dev/null)" && [[ -n "${git_rev}" ]]; then
  changes="$(source_changes)"
  if [[ -n "${changes}" ]] && only_version_written; then
    changes="$(source_changes ":(exclude)${package_file}")"
  fi
  build_stamp="${git_rev}"
  if [[ -n "${changes}" ]]; then
    build_stamp="${build_stamp}-dirty"
  fi
fi
stamp_pkg="github.com/aoagents/agent-orchestrator/backend/internal/daemonmeta"
# `ao --version` printed a bare "dev" from every source build because nothing set
# cli.Version/Commit/Date — they are declared as ldflags vars and only release
# tooling ever filled them, so the one command a user runs to answer "which build
# is this?" answered "dev". Same -ldflags, three more -X.
cli_pkg="github.com/aoagents/agent-orchestrator/backend/internal/cli"
cli_version="$(git -C "${repo_root}" describe --tags --always --dirty 2>/dev/null || echo dev)"
build_date="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
(cd "${backend_dir}" && go build -ldflags "\
  -X ${stamp_pkg}.buildStamp=${build_stamp} \
  -X ${cli_pkg}.Version=${cli_version} \
  -X ${cli_pkg}.Commit=${build_stamp} \
  -X ${cli_pkg}.Date=${build_date}" -o "${binary_path}" ./cmd/ao)

if ! install_dir="$(select_install_dir)"; then
  printf 'Could not find a writable directory on PATH for ao\n' >&2
  exit 1
fi
install_path="${install_dir}/${binary_name}"
shim_path=""

install_file "${binary_path}" "${install_path}"

if [[ -n "${goexe}" ]]; then
  shim_path="${install_dir}/ao"
  printf '%s\n' \
    '#!/usr/bin/env bash' \
    'script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"' \
    'exec "${script_dir}/ao.exe" "$@"' > "${shim_path}"
  chmod +x "${shim_path}"
fi

resolved="$(resolve_ao)"
if [[ -z "${resolved}" ]]; then
  printf 'ao did not resolve on PATH after installing %s\n' "${install_path}" >&2
  exit 1
fi
resolved_path="$(absolute_path "${resolved}")"
install_abs_path="$(absolute_path "${install_path}")"
shim_abs_path=""
if [[ -n "${shim_path}" ]]; then
  shim_abs_path="$(absolute_path "${shim_path}")"
fi
if [[ "${resolved_path}" != "${install_abs_path}" && "${resolved_path}" != "${shim_abs_path}" ]]; then
  printf 'ao resolves to %s, expected %s\n' "${resolved}" "${install_path}" >&2
  if [[ "${resolved_path}" == *.app/* ]]; then
    printf 'That path is inside a macOS .app bundle — the desktop app'"'"'s own daemon. It is deliberately\n' >&2
    printf 'not an install target (writing there breaks the bundle signature), so put %s\n' "${install_dir}" >&2
    printf 'ahead of it on PATH, or update the app with scripts/install-desktop-app.sh instead.\n' >&2
  fi
  exit 1
fi

printf 'Built %s\n' "${binary_path}"
