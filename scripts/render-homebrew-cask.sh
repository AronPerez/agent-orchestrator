#!/usr/bin/env bash
# Prints the fork's Homebrew cask for a release (RELEASING.md, "Homebrew").
#
#   scripts/render-homebrew-cask.sh <X.Y.Z-fork.N> <path to the release's SHA256SUMS>
set -euo pipefail

version="${1:?usage: render-homebrew-cask.sh <version> <SHA256SUMS>}"
sums="${2:?usage: render-homebrew-cask.sh <version> <SHA256SUMS>}"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+-fork\.[0-9]+$ ]] || {
	echo "Version '$version' is not X.Y.Z-fork.N." >&2
	exit 1
}

checksum() {
	local file="Orchestrator-darwin-$1-$version.zip" sha
	sha="$(awk -v file="$file" '$2 == file { print $1 }' "$sums")"
	[[ "$sha" =~ ^[0-9a-f]{64}$ ]] || {
		echo "No checksum for $file in $sums." >&2
		return 1
	}
	printf '%s' "$sha"
}
arm="$(checksum arm64)"
intel="$(checksum x64)"

# `agent-orchestrator` is upstream's cask in homebrew/cask, and installs the
# same app, hence the different name and the conflict.
cat <<EOF
cask "agent-orchestrator-fork" do
  arch arm: "arm64", intel: "x64"

  version "$version"
  sha256 arm:   "$arm",
         intel: "$intel"

  url "https://github.com/AronPerez/agent-orchestrator/releases/download/v#{version}/Orchestrator-darwin-#{arch}-#{version}.zip"
  name "Agent Orchestrator"
  desc "Fork build of the supervisor for coding agents running in parallel"
  homepage "https://github.com/AronPerez/agent-orchestrator"

  livecheck do
    url :url
    regex(/^v?(\d+(?:\.\d+)+-fork\.\d+)$/i)
    strategy :github_latest
  end

  auto_updates true
  conflicts_with cask: "agent-orchestrator"
  depends_on macos: :ventura

  app "Agent Orchestrator.app"
  binary "#{appdir}/Agent Orchestrator.app/Contents/Resources/daemon/ao"

  uninstall quit: "dev.agent-orchestrator.desktop"

  zap trash: [
    "~/Library/Caches/agent-orchestrator-updater",
    "~/Library/Preferences/dev.agent-orchestrator.desktop.plist",
    "~/Library/Saved Application State/dev.agent-orchestrator.desktop.savedState",
  ]
end
EOF
