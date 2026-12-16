# Releasing this fork

This fork (`AronPerez/agent-orchestrator`) publishes its own GitHub Releases for
macOS and Linux. People download and set them up themselves. The desktop app's
updater follows **only** this fork's releases.

- Workflow: [`.github/workflows/fork-release.yml`](.github/workflows/fork-release.yml)
- Publishing a release also updates the Homebrew tap and the
  [container image](#run-with-docker).
- Releases are cut from **`develop`**. `main` mirrors upstream and is never released.
- A tag push builds everything and creates a **draft**. A person reviews the
  draft and publishes it. The workflow never publishes, pushes tags, or edits
  or deletes a release.
- Release tags are **signed** and pushed by the maintainer only. Agents and
  automation never create or push release tags.

## Versions and tags

Tags are `vX.Y.Z-fork.N`:

- `X.Y.Z` is `frontend/package.json` on the tagged `develop` commit, and names
  the newest upstream stable release the fork contains. The workflow refuses a
  tag whose `X.Y.Z` differs.
- `N` starts at `1` for each base version and goes up by one per release:
  `v0.15.10-fork.1`, `v0.15.10-fork.2`, then `v0.15.11-fork.1`.

**Raising the base.** Upstream stamps versions from its tags and does not keep
`package.json` current, so a sync does not move the base by itself. When
`develop` has all of a newer upstream stable release, set `version` in
`frontend/package.json` and `frontend/package-lock.json` in a pull request:

```sh
cd frontend && npm version X.Y.Z --no-git-tag-version
```

Upstream cuts stable releases from a release branch, so a release tag is not an
ancestor of its `main`: check that the release's changes are in, not its commit.
Never lower the base, because installed apps do not update to a lower version.

The `-fork.N` suffix is stamped from the tag at build time; never add it to
`package.json`. Fork tags never collide with upstream's `vX.Y.Z` tags, and they
sort correctly across bases (`0.15.3-fork.2 < 0.15.10-fork.1`). The app treats
`-fork.N` builds as the Stable channel.

## One-time setup: Apple signing secrets

macOS releases are always signed with an Apple Developer ID and notarized. A
tag build **fails** if any of these six secrets of the `fork-release`
environment is missing; it never ships an unsigned Mac build. You need a paid
[Apple Developer Program](https://developer.apple.com/programs/) membership
(USD 99 per year).

### First: the `fork-release` environment

The jobs that sign the macOS app and update the Homebrew tap run in the GitHub
environment `fork-release`. It holds their secrets, and each run waits there
until you approve it. Create it once under the repository's
**Settings → Environments → New environment**, named `fork-release`:

- **Required reviewers:** yourself. Leave **Prevent self-review** off, so you
  can approve your own runs.
- **Deployment branches and tags:** **Selected branches and tags**, with the
  branch `develop` and the tag `v*-fork.*`.
- Untick **Allow administrators to bypass configured protection rules**.

An unsigned dry run uses the environment `fork-unsigned` instead. GitHub
creates it on first use; it has no secrets and waits for nobody. Keep it that
way: never add a secret there.

Add the secrets below with the GitHub CLI from a terminal on your Mac.
`gh secret set` reads the value from stdin or prompts for it, so the value
never lands in a file or your shell history. Or use the environment's own page,
**Settings → Environments → fork-release → Add environment secret**.

GitHub never shows a stored value again, so keep the originals: the `.p12`, its
password and the `.p8` belong in your password manager. Delete any other copies.

### 1. `CSC_LINK`: the Developer ID certificate (.p12), base64

1. On your Mac, open **Keychain Access → Certificate Assistant → Request a
   Certificate From a Certificate Authority…**. Enter your email, choose
   **Saved to disk**, and save the `.certSigningRequest` file.
2. Open [developer.apple.com → Certificates](https://developer.apple.com/account/resources/certificates/list)
   and click **+**. Choose **Developer ID Application** (G2 Sub-CA), upload
   the request, download the `.cer`, and double-click it to add it to your
   login keychain.
3. In Keychain Access → **My Certificates**, select
   **Developer ID Application: <Your Name> (<TEAMID>)** (it shows a private
   key under it). Choose **File → Export Items…**, save as
   `DeveloperID.p12`, and set a strong export password.
4. Store it:

   ```sh
   base64 -i DeveloperID.p12 | gh secret set CSC_LINK --env fork-release -R AronPerez/agent-orchestrator
   ```

### 2. `CSC_KEY_PASSWORD`: the .p12 export password

```sh
gh secret set CSC_KEY_PASSWORD --env fork-release -R AronPerez/agent-orchestrator   # paste the password at the prompt
```

### 3. `APPLE_SIGNING_IDENTITY`: the certificate's full name

```sh
security find-identity -v -p codesigning
# copy the quoted name, e.g. Developer ID Application: Jane Doe (AB12CD34EF)
gh secret set APPLE_SIGNING_IDENTITY --env fork-release -R AronPerez/agent-orchestrator   # paste it at the prompt
```

### 4–6. App Store Connect API key for notarization

1. Open [App Store Connect → Users and Access → Integrations → App Store Connect API](https://appstoreconnect.apple.com/access/integrations/api),
   choose **Team Keys**, and generate a key with the **Developer** role.
2. Download `AuthKey_<KEYID>.p8`. Apple lets you download it **once**.
3. Note the **Key ID** (in the key's row) and the **Issuer ID** (above the list).
4. Store them:

   ```sh
   base64 -i AuthKey_<KEYID>.p8 | gh secret set APPLE_API_KEY_BASE64 --env fork-release -R AronPerez/agent-orchestrator
   gh secret set APPLE_API_KEY_ID --env fork-release -R AronPerez/agent-orchestrator   # paste the Key ID
   gh secret set APPLE_API_ISSUER --env fork-release -R AronPerez/agent-orchestrator   # paste the Issuer ID (a UUID)
   ```

Check that all six exist (values are never shown):

```sh
gh secret list --env fork-release -R AronPerez/agent-orchestrator
```

### Optional repository variables

| Variable | Default when unset |
|---|---|
| `VITE_WORKOS_CLIENT_ID` | The WorkOS client ID the app already ships (`frontend/src/main/cloud-auth.ts`). It is a public OAuth client ID, not a secret. |
| `VITE_AO_TEAMS` | Unset gives stable builds no Teams; `on` or `off` forces it. |

## One-time setup: signing your release tags

Every release tag is signed (`git tag -s`), so GitHub shows it as **Verified**.
SSH signing is simplest if you already push over SSH; GPG works too. In both
cases the tag's email (`git config user.email`) must be a verified email on
your GitHub account.

**SSH key** (replace the path with your own public key):

```sh
git config --global gpg.format ssh
git config --global user.signingkey ~/.ssh/id_ed25519.pub
git config --global tag.gpgSign true
# Let `git tag -v` check your own SSH signatures locally.
git config --global gpg.ssh.allowedSignersFile ~/.ssh/allowed_signers
echo "$(git config user.email) $(cat ~/.ssh/id_ed25519.pub)" >> ~/.ssh/allowed_signers
# Register the same key on GitHub as a SIGNING key (separate from its
# authentication entry). gh needs the admin:ssh_signing_key scope once.
gh auth refresh -s admin:ssh_signing_key
gh ssh-key add ~/.ssh/id_ed25519.pub --type signing --title "release tag signing"
```

**GPG key:**

```sh
gpg --full-generate-key                  # use your GitHub-verified email
gpg --list-secret-keys --keyid-format=long   # copy the key id after the slash on the "sec" line
# Select OpenPGP explicitly: a gpg.format of ssh left from SSH signing would
# make git read the key id below as an SSH key path, and git tag -s would fail.
git config --global gpg.format openpgp
git config --global user.signingkey <KEYID>
git config --global tag.gpgSign true
# Register the public key on GitHub. gh needs the write:gpg_key scope once.
gpg --armor --export <KEYID> > release-signing-key.asc
gh auth refresh -s write:gpg_key
gh gpg-key add release-signing-key.asc --title "release tag signing"
rm release-signing-key.asc
```

On GitHub, **Settings → SSH and GPG keys** should now list the key under
**Signing keys** (SSH) or **GPG keys**.

## One-time setup: Homebrew tap

Publishing a release puts the macOS app into the fork's tap,
[`AronPerez/homebrew-tap`](https://github.com/AronPerez/homebrew-tap), through
[`.github/workflows/fork-packages.yml`](.github/workflows/fork-packages.yml).
The workflow needs the tap to exist and an SSH deploy key that can write to it
and nothing else, stored in the `fork-release` environment (create it first, as
in "Apple signing secrets" above). Run this once, from a terminal on your Mac:

```sh
gh repo create AronPerez/homebrew-tap --public --add-readme \
  --description "Homebrew casks for the AronPerez Agent Orchestrator fork"

# The key pair lives in a private temporary directory just long enough to
# register the public half on the tap and store the private half as a secret.
(
  set -e
  dir="$(mktemp -d)"
  trap 'rm -rf "$dir"' EXIT
  ssh-keygen -q -t ed25519 -N '' -C ao-tap-publish -f "$dir/key"
  gh repo deploy-key add "$dir/key.pub" -R AronPerez/homebrew-tap --allow-write --title ao-tap-publish
  gh secret set HOMEBREW_TAP_DEPLOY_KEY --env fork-release -R AronPerez/agent-orchestrator < "$dir/key"
)

gh repo deploy-key list -R AronPerez/homebrew-tap          # ao-tap-publish, read-write
gh secret list --env fork-release -R AronPerez/agent-orchestrator   # HOMEBREW_TAP_DEPLOY_KEY
```

Whoever holds that key can change what `brew install` downloads. To replace it,
delete it with `gh repo deploy-key delete` and run the block above again,
without the `gh repo create` line.

## One-time setup: remove earlier copies

If these seven names also exist as repository secrets from an earlier setup,
delete them once a signed dry run is green. First check that the environment
holds all seven. A green run does not show that by itself: a job in an
environment also gets the repository's secrets.

```sh
gh secret list --env fork-release -R AronPerez/agent-orchestrator   # all seven must be listed
```

Delete only when all seven are listed:

```sh
for name in CSC_LINK CSC_KEY_PASSWORD APPLE_SIGNING_IDENTITY APPLE_API_KEY_BASE64 APPLE_API_KEY_ID APPLE_API_ISSUER HOMEBREW_TAP_DEPLOY_KEY; do
  gh secret delete "$name" -R AronPerez/agent-orchestrator
done
gh secret list -R AronPerez/agent-orchestrator   # none of the seven
```

The environment is then the only place that holds them.

## Cutting a release

Only the maintainer pushes release tags, and always as signed tags. Agents may
prepare everything up to step 3 and report that it is ready, but never tag.

Approve only a run for a tag you pushed or a run you started yourself, and
reject every other one. A run that waits holds up the next one, so do not
leave it waiting.

1. **Check `develop`.** CI is green and the changes you want are merged.
2. **Pick the version.** Base = `jq -r .version frontend/package.json` on
   `origin/develop`. `N` = one more than the newest `v<base>-fork.*` tag, or `1`.
3. **Dry run (recommended).** It builds and signs everything, then uploads
   the files as run artifacts without creating a release:

   ```sh
   gh workflow run fork-release.yml -R AronPerez/agent-orchestrator \
     -f ref=develop -f version=0.15.10-fork.1
   ```

   The macOS jobs of a signed dry run wait until you approve them (the run's
   page → **Review deployments** → `fork-release` → **Approve and deploy**). A
   signed build is made only from a commit on `develop`. Before the Apple secrets
   exist, or to try another branch, add `-f skip-mac-signing=true`. That builds
   macOS unsigned, and only a dry run may do so.
4. **Sign the tag and push it** (maintainer only):

   ```sh
   git fetch origin develop
   git tag -s v0.15.10-fork.1 origin/develop -m "Orchestrator v0.15.10-fork.1"
   git tag -v v0.15.10-fork.1                    # must report a good signature
   git push origin refs/tags/v0.15.10-fork.1
   ```

   The macOS jobs wait until you approve them (the run's page →
   **Review deployments** → `fork-release` → **Approve and deploy**).

   The workflow checks the version, that the commit is on `develop`, and that
   no published release uses the tag. It then builds, signs and notarizes the
   apps. Just before creating the **draft** release it checks again, this time
   for drafts too, and stops if any release or draft already uses the tag. The
   tag's page on GitHub shows **Verified**.
5. **Review the draft** on the Releases page:
   - Assets: four macOS zips (versioned and stable-named) and two dmgs, the Linux AppImage (versioned and
     stable-named), its `.blockmap`, `.deb`, `.rpm`, `ao-host-linux-x64.tar.gz`,
     `ao-host-linux-arm64.tar.gz`, `latest-mac.yml`, `latest-linux.yml` and
     `SHA256SUMS`.
   - Notes: generated from the PRs merged since the previous published fork
     release, under an install header.
6. **Publish.** Edit the draft, keep **Set as the latest release** checked, and
   click **Publish release**. Or run
   `gh release edit v0.15.10-fork.1 -R AronPerez/agent-orchestrator --draft=false --latest`.
   Installed apps see the update on their next check, and `bootstrap-fork-host.sh`
   installs it by default.
7. **Check the tap.** Publishing starts the **Fork packages** workflow. Its job
   waits until you approve it (the run's page → **Review deployments** →
   `fork-release` → **Approve and deploy**), each time it runs.

   It installs the new cask on a macOS runner and only then pushes it to the
   tap. If it fails, fix the cause and run it again:

   ```sh
   gh workflow run fork-packages.yml -R AronPerez/agent-orchestrator -f tag=v0.15.10-fork.1
   ```

   It only ever takes the release GitHub marks as latest.
8. **Check the image.** Publishing also starts the **Fork image** workflow,
   which puts the release on `ghcr.io` ([Run with Docker](#run-with-docker)).

**Redoing a release.** If a draft is wrong, delete the draft
(`gh release delete <tag>`) and fix `develop`. Then cut the **next** number
(`-fork.N+1`) instead of moving a tag that may already have been fetched.

### Re-signing an existing tag

To replace an unsigned tag with a signed one **on the same commit**, for
example one pushed before tags were signed, follow these steps. The existing
draft stays valid, because its assets were built from that same commit.

A tag push runs the workflow **as it was at the tagged commit**. The guard
that refuses a second draft exists only in commits that contain it, so first
check which case you are in:

```sh
commit="$(git rev-parse 'v0.15.3-fork.1^{commit}')"
git show "$commit:.github/workflows/fork-release.yml" \
  | grep -q 'Refuse a tag that already has a release or draft' \
  && echo "guarded" || echo "PRE-GUARD: cancellation in step 3 is required"
```

1. **Let the tag's release run finish** and create its draft. Re-tagging
   earlier is also safe: the new run waits behind the current one, which makes
   cancelling it (step 3) easier.
2. **Re-create the tag, signed, on the same commit**, and check it before
   pushing:

   ```sh
   git fetch origin --tags
   commit="$(git rev-parse 'v0.15.3-fork.1^{commit}')"
   git tag -s -f v0.15.3-fork.1 "$commit" -m "Orchestrator v0.15.3-fork.1"
   git tag -v v0.15.3-fork.1                       # good signature
   git rev-parse 'v0.15.3-fork.1^{commit}'         # must still print $commit
   git push -f origin refs/tags/v0.15.3-fork.1
   ```

3. **Cancel the run the push starts, and confirm it was cancelled.** It would
   only rebuild the same commit. For a **pre-guard** tag (such as
   `v0.15.3-fork.1`) this step is required: that commit's workflow cannot see
   the existing draft, so a run that is not cancelled rebuilds everything and
   creates a **second draft**. For a guarded tag, a missed run still rebuilds
   but stops before creating a second draft.

   ```sh
   gh run list -R AronPerez/agent-orchestrator -w fork-release.yml -e push -L 3
   gh run cancel <id of the new run> -R AronPerez/agent-orchestrator
   gh run view <id of the new run> -R AronPerez/agent-orchestrator --json status,conclusion
   # must show "status":"completed","conclusion":"cancelled"
   ```

   If a second draft appears anyway, keep the one created first and delete the
   other. Compare their creation times in
   `gh api repos/AronPerez/agent-orchestrator/releases --jq '.[] | select(.tag_name=="v0.15.3-fork.1") | [.id, .draft, .created_at] | @tsv'`,
   then run `gh api -X DELETE repos/AronPerez/agent-orchestrator/releases/<id of the newer draft>`.

4. **Check and publish.** The tag's page shows **Verified**. Then publish the
   original draft (step 6 above).

## Telemetry is off in fork builds

Fork releases send no Sentry error reports and no PostHog analytics.

- No Sentry DSN or PostHog key is committed, and `fork-release.yml` passes
  none. It also leaves `AO_PUBLISHED_BUILD` unset, so no build is treated as one
  that reports errors. Keep it that way: after an upstream sync,
  `release-workflows.test.ts`, `telemetry-defaults.test.ts` and the mobile
  `runtime.fork.test.ts` fail if a key or the marker comes back.
- Both switches in Settings > General > Privacy are off for a new install. An
  install from an earlier fork build is switched off once, on its first start.
  A choice made after that is kept.
- Turning a switch on sends nothing without a key, and Settings says so. To use
  your own PostHog project, set `VITE_AO_POSTHOG_KEY` when building the app and
  `AO_TELEMETRY_POSTHOG_KEY` where the daemon runs. On a headless host, also
  delete `telemetry_opt_out` from the data directory and restart `ao serve`.

## Release assets

| Asset | For |
|---|---|
| `agent-orchestrator-darwin-arm64.dmg`, `agent-orchestrator-darwin-x64.dmg` | macOS first install (Apple silicon, Intel) |
| `Orchestrator-darwin-{arm64,x64}-<version>.zip` | macOS in-app updates (read through `latest-mac.yml`) |
| `agent-orchestrator-darwin-{arm64,x64}.zip` | `ao start` and `setup-self-hosted.sh` on macOS |
| `agent-orchestrator-linux-x64.AppImage` | Linux desktop, any distro |
| `Orchestrator-<version>.AppImage` (+ `.blockmap`) | Linux in-app updates (read through `latest-linux.yml`) |
| `agent-orchestrator-linux-x64.deb`, `agent-orchestrator-linux-x64.rpm` | Debian/Ubuntu, Fedora/RHEL/openSUSE |
| `ao-host-linux-x64.tar.gz`, `ao-host-linux-arm64.tar.gz` | Headless self-hosted hosts (daemon, ACP runtime, tmux) |
| `latest-mac.yml`, `latest-linux.yml` | Update feeds |
| `SHA256SUMS` | Checksums of every other asset |

There is no arm64 Linux desktop build, and no Windows build for fork releases.

## Installing

The fork app uses the same app identity and the same `~/.ao` data directory as
upstream Orchestrator. **Installing it replaces an upstream install.** Going
back to an upstream build later may mean running older code against data this
build has already migrated.

**macOS.** Open the dmg for your chip and drag **Agent Orchestrator** to
Applications. The build is signed and notarized, so it opens without
Gatekeeper warnings and updates itself.

**macOS with Homebrew** (macOS 13 or newer) installs the same app and puts `ao`
on your `PATH`:

```sh
brew install --cask aronperez/tap/agent-orchestrator-fork
```

If Agent Orchestrator is already in Applications, add `--force` to replace it.
Homebrew's own `agent-orchestrator` cask is **upstream's** build, not this one,
and the two cannot be installed together. The app still updates itself, so
`brew upgrade` skips it unless you pass `--greedy`.

**Linux AppImage.**

```sh
chmod +x agent-orchestrator-linux-x64.AppImage
./agent-orchestrator-linux-x64.AppImage
```

The AppImage updates itself.

**Debian or Ubuntu:** `sudo apt install ./agent-orchestrator-linux-x64.deb`.
**Fedora or RHEL:** `sudo dnf install ./agent-orchestrator-linux-x64.rpm`.
These packages do not update themselves: install each new release the same way.

**Headless host (Debian/Ubuntu, x64 or arm64).** Run as the host user, not root:

```sh
curl -fsSL https://raw.githubusercontent.com/AronPerez/agent-orchestrator/develop/scripts/bootstrap-fork-host.sh | bash
# a specific release:                    ... | bash -s -- --release v0.15.3-fork.1
# build develop from source instead:     ... | bash -s -- --ref develop
```

It downloads `ao-host-linux-<arch>.tar.gz` from the release and checks it
against `SHA256SUMS` and GitHub's asset digest. It then installs the host with
`setup-self-hosted.sh` from the same tag, as a systemd user service. Re-run it
to upgrade.

### Verifying a download

```sh
# Linux
sha256sum --check --ignore-missing SHA256SUMS
# macOS
grep ' agent-orchestrator-darwin-arm64.dmg$' SHA256SUMS | shasum -a 256 -c -
spctl --assess -vv "/Applications/Agent Orchestrator.app"   # expect: source=Notarized Developer ID
```

## Run with Docker

Each published release is also a container image of the headless host (the
daemon and the `ao` CLI) for `linux/amd64` and `linux/arm64`, listed on the
repository's **Packages** tab:

- `ghcr.io/aronperez/agent-orchestrator:<version>`, for example `0.15.3-fork.2`
- `ghcr.io/aronperez/agent-orchestrator:latest`, the release GitHub marks as latest

It is the release's own `ao-host-linux-*.tar.gz` on Debian slim, so `ao version`
inside it reports the release commit. Telemetry is off, as in every fork build.

```sh
docker run -d --name ao --hostname ao-docker --restart unless-stopped \
  -p 3011:3011 -v ao-data:/data \
  ghcr.io/aronperez/agent-orchestrator:latest

docker inspect -f '{{.State.Health.Status}}' ao   # healthy after a few seconds
docker logs ao
```

**What is inside.** The daemon, `ao`, its chat runtime (with its own Node) and
tmux, plus `git`, `gh`, `ssh` and `curl`. It runs as the user `ao` (uid 1000)
and holds no secrets or sign-ins.

**What is not.** No agent CLI, no `npm`, compiler or other project toolchain, and
no browser. `cloudflared` is not baked in; the daemon downloads its own pinned
copy if you ask for a tunnel.

### Data

Everything is in the one volume at `/data`: the database, worktrees, logs and
remote-access settings, and in `/data/home` (the container's `HOME`) the agent
CLIs you install, their sign-ins, `git` and `gh` settings and your clones. It
holds credentials, so back it up and share it accordingly.

- Without `-v ao-data:/data`, Docker makes an anonymous volume that a new
  container does not reuse.
- A bind-mounted directory must be writable by uid 1000.
- Use one container per volume.
- The container's own `/tmp` and anything installed outside `/data` are lost
  when you replace it.

**Upgrading** replaces the container and keeps the volume. Running agents stop
with the old container. Their sessions and worktrees are kept, and one with a
saved conversation resumes with `ao session restore <id>`.

```sh
docker pull ghcr.io/aronperez/agent-orchestrator:latest
docker rm -f ao   # then the `docker run` above again
```

The desktop app cannot update a container host in place; upgrade it this way.

### Agent CLIs and projects

Install the agents you use into the volume with their own installers, then sign
in. They survive upgrades.

```sh
docker exec -it ao bash
curl -fsSL https://claude.ai/install.sh | bash             # Claude Code
curl -fsSL https://chatgpt.com/codex/install.sh | sh       # Codex
curl -fsSL https://antigravity.google/cli/install.sh | bash   # Antigravity (agy)
claude          # or `codex`, `agy`: follow the sign-in prompt

gh auth login && gh auth setup-git
gh repo clone OWNER/REPO ~/projects/REPO
ao project add --path ~/projects/REPO
ao agent ls --refresh
```

For tools that need `apt-get` or `npm`, build your own image on top and use it
in place of the one above:

```dockerfile
FROM ghcr.io/aronperez/agent-orchestrator:latest
USER root
RUN apt-get update && apt-get install -y --no-install-recommends nodejs npm build-essential \
 && rm -rf /var/lib/apt/lists/*
USER ao
```

### Pairing with a desktop

The daemon's API on port 3001 has no authentication and stays inside the
container. Other machines use the authenticated listener on 3011, which is off
until you turn it on:

```sh
docker exec ao ao remote on --lan-only   # opens 3011 and prints a one-time code
docker exec ao ao remote pair            # a new code, for another device
```

In the desktop app, turn on remote hosts in **Settings → General**, then open
**Settings → Remote hosts → Add host**. Enter the address of the **Docker
machine** (`http://<machine>:3011`, not the container address `ao` prints) and
the code. A code pairs one device, within 10 minutes. Pairing and the listener
survive restarts and upgrades.

Port 3011 is plain HTTP, so publish it only on a network you trust, for example
a Tailscale address (`-p 100.x.y.z:3011:3011`).

Without a reachable port, a Cloudflare quick tunnel gives an HTTPS address and
needs no `-p`. Cloudflare can read that traffic, and the address changes on
restart. If LAN access is already on, run `ao remote off` first.

```sh
docker exec ao ao remote-host enable --tunnel-only
docker exec ao ao remote        # repeat until it shows an https:// address
docker exec ao ao remote pair
```

### Publishing the image (maintainer)

[`.github/workflows/fork-image.yml`](.github/workflows/fork-image.yml) runs when
a person publishes a fork release; a draft never becomes an image. It builds
each architecture from that release's checksummed host package, tests the
container, pushes it with an SBOM and provenance, and then tags it. `latest`
moves only for the release GitHub marks as latest. It needs no secret.

To publish the image of an existing release, or to retry a failed run:

```sh
gh workflow run fork-image.yml -R AronPerez/agent-orchestrator -f tag=v0.15.3-fork.2
```

A hand-run uses the `Dockerfile` of the branch it runs on (`develop`) with the
release's own binaries.

**Once, after the first run:** a new package is private. Open
[the package's settings](https://github.com/users/AronPerez/packages/container/agent-orchestrator/settings),
then **Danger Zone → Change visibility → Public**, and confirm with the package
name. GitHub does not allow making a public package private again. Check from a
signed-out shell with `docker logout ghcr.io && docker pull ghcr.io/aronperez/agent-orchestrator:latest`.

## How the updater stays on the fork

- Every build bakes `AronPerez/agent-orchestrator` into `app-update.yml`
  (`AO_RELEASE_REPO`). The workflow fails if the baked repo is anything else.
- Stable reads the fork's latest published release and its
  `latest-mac.yml` or `latest-linux.yml`. Drafts are invisible until published.
- `ao start` and `scripts/setup-self-hosted.sh` download from this fork's
  releases (`setup-self-hosted.sh` honors `AO_RELEASE_REPO=owner/repo`). Before
  this, a bare `setup-self-hosted.sh` installed upstream's latest host build.
- A self-hosted service keeps that `AO_RELEASE_REPO` in its `run-daemon.sh`,
  and remote host updates from the desktop pass it back to the installer, so
  an overridden host keeps updating from the same repo. A host installed with
  an override before this was kept needs one fresh (non-`--upgrade`) run of
  `setup-self-hosted.sh` with `AO_RELEASE_REPO` set to record it.
- The minimum-version check reads
  [`desktop-version-floor.json`](desktop-version-floor.json) from this fork's
  `develop`. A sync can bring in upstream's `min` or `latest` without a
  conflict, so `frontend/src/main/fork-release-feed.test.ts` pins both; a
  deliberate change edits the file and the test together. Set `latest` to
  nudge users to update. Set `min` only to **block** every older build: they
  get a forced-quit dialog. The check ignores the `-fork.N` part, so it cannot
  require `fork.2` over `fork.1`.
- The fork publishes no `nightly` or `pr<N>` feeds. A fork install set to
  Nightly finds no update; it never falls back to upstream.

## Troubleshooting

| Error | Fix |
|---|---|
| `Missing signing secrets in the fork-release environment: …` | Add the named secrets to the `fork-release` environment (above). Only a dry run may use `skip-mac-signing`. |
| `Version base X.Y.Z does not match frontend/package.json` | Tag `v<package.json version>-fork.N`. |
| `… is not on develop. Signed builds are made from develop only.` | Tag a commit on `origin/develop`. For a dry run of another branch, set `skip-mac-signing`; macOS is then built unsigned. |
| `A published release for <tag> already exists` | Cut the next `-fork.N`. |
| `<tag> already has a release or draft, so no new draft was created` | Expected after re-pushing a guarded tag (for example, re-signed): keep the existing draft. To rebuild on purpose, delete that draft first. |
| Two drafts for one tag | A re-pushed **pre-guard** tag ran without the guard (see "Re-signing an existing tag", step 3). Keep the one created first and delete the other. |
| The tag shows **Unverified** on GitHub | Add the signing key to your GitHub account (signing key, not only authentication key) and sign with a GitHub-verified email; see "Signing your release tags". |
| Notarization step fails | Check that the API key has the Developer role and that `APPLE_API_ISSUER` is the Issuer ID, not the Key ID. |
| `The fork-release environment has no HOMEBREW_TAP_DEPLOY_KEY` | Do the "Homebrew tap" setup above, then run **Fork packages** again with the tag. |
| `… is not the latest published release, so the tap is left alone` | Publish with **Set as the latest release** checked, or pass the tag that is latest. |
| `Permission denied (publickey)` while pushing the cask | The secret does not match a read-write deploy key on the tap. Replace the key (above). |
| `<tag> has no published release` (Fork image) | Publish the draft first; only published releases become images. |
| `denied` or `unauthorized` on `docker pull` | The package is still private. See "Run with Docker", "Publishing the image". |
