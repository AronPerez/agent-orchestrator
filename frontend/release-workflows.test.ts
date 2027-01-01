import { execFile } from "node:child_process";
import { chmod, mkdtemp, readdir, readFile, rm, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import { describe, expect, it } from "vitest";

const repositoryRoot = path.resolve(import.meta.dirname, "..");
const execFileAsync = promisify(execFile);
const releaseMutationPatterns = [
  /gh release (?:create|delete|edit|publish|upload)\b/,
  /gh api(?=[^\n]*(?:releases|git\/refs\/tags))(?=[^\n]*(?:(?:--method|-X)\s+(?:DELETE|PATCH|POST|PUT)))[^\n]*/,
  /curl(?=[^\n]*(?:releases|git\/refs\/tags))(?=[^\n]*(?:(?:--request|-X)\s*(?:DELETE|PATCH|POST|PUT)))[^\n]*/,
  /github\.rest\.repos\.(?:createRelease|deleteRelease|updateRelease|uploadReleaseAsset)\b/,
  /uses:\s*(?:actions\/create-release|ncipollo\/release-action|softprops\/action-gh-release)@/,
  /git tag\b(?![^\n]*(?:--list\b|-l\b|--contains\b|--no-contains\b|--points-at\b|--merged\b|--no-merged\b|--sort\b|--column\b|--ignore-case\b|--verify\b|-v\b|-n\d*\b))[^\n]*\S/,
  /git push\b[^\n]*(?:--tags\b|--follow-tags\b|refs\/tags\/|\btag\s+\S+|\bv?\d+\.\d+\.\d+(?:[-+][^\s]+)?\b)/,
  /electron-forge publish/,
  /npm run publish/,
];

type WorkflowSource = { name: string; contents: string };

// stepRunScript returns the `run: |` body of the workflow step with this name,
// dedented, so a step's shell can be executed exactly as written.
function stepRunScript(workflow: string, stepName: string): string {
  const lines = workflow.split("\n");
  const nameAt = lines.findIndex((line) => line.trim() === `- name: ${stepName}`);
  if (nameAt < 0) throw new Error(`no step named ${stepName}`);
  const runAt = lines.findIndex((line, index) => index > nameAt && line.trim() === "run: |");
  const body: string[] = [];
  const indent = lines[runAt + 1].length - lines[runAt + 1].trimStart().length;
  for (const line of lines.slice(runAt + 1)) {
    if (line.trim() !== "" && line.length - line.trimStart().length < indent) break;
    body.push(line.slice(indent));
  }
  return body.join("\n");
}

// The one workflow allowed to create a release: the fork's tag-triggered
// draft publisher (RELEASING.md). It is held to the stricter checks in its own
// test below instead of the blanket ban. Do not add names here.
const FORK_RELEASE_WORKFLOW = "fork-release.yml";
const FORK_RELEASE_EXEMPT_PATTERNS = [
  releaseMutationPatterns[0].source,
  "write-enabled release workflow",
];

function findReleaseMutationViolations(workflows: WorkflowSource[]) {
  return workflows.flatMap(({ name, contents }) => {
    const logicalCommands = contents.replace(/\\\r?\n[ \t]*/g, " ");
    const violations = releaseMutationPatterns
      .filter((pattern) => pattern.test(logicalCommands))
      .map((pattern) => `${name}: ${pattern.source}`);

    if (
      /contents:\s*write/.test(contents) &&
      /(?:\brelease\b|git\/refs\/tags)/i.test(contents)
    ) {
      violations.push(`${name}: write-enabled release workflow`);
    }

    return violations;
  });
}

// A release built from an older ref must not skip the check because that ref lacks the script.
function expectAbiCheckFromWorkflowCommit(workflow: string) {
  expect(workflow).toMatch(
    /ref: \$\{\{ github\.workflow_sha \}\}\n\s+path: abi-tools\n\s+sparse-checkout: frontend\/scripts\/check-linux-abi\.mjs/,
  );
  expect(workflow).toContain("node ../abi-tools/frontend/scripts/check-linux-abi.mjs");
  expect(workflow).not.toMatch(/-f (?:\.\/)?scripts\/check-linux-abi\.mjs/);
}

describe("desktop release workflows", () => {
  const workflowsDirectory = path.join(repositoryRoot, ".github", "workflows");
  const artifactBuilder = path.join(workflowsDirectory, "build-artifacts.yml");

  async function readWorkflows() {
    const names = (await readdir(workflowsDirectory)).filter((name) =>
      /\.ya?ml$/.test(name),
    );
    return Promise.all(
      names.map(async (name) => ({
        name,
        contents: await readFile(path.join(workflowsDirectory, name), "utf8"),
      })),
    );
  }

  it("removes obsolete public release mutation workflows", async () => {
    for (const name of [
      "frontend-release.yml",
      "feature-release-cleanup.yml",
    ]) {
      await expect(
        stat(path.join(workflowsDirectory, name)),
      ).rejects.toMatchObject({ code: "ENOENT" });
    }
  });

  it("prevents a public desktop tag publisher from returning", async () => {
    const workflows = await readWorkflows();

    expect(workflows.map(({ contents }) => contents).join("\n")).not.toContain(
      "desktop-v*",
    );
  });

  it("prevents public workflows from mutating releases or release tags", async () => {
    const workflows = await readWorkflows();

    expect(
      findReleaseMutationViolations(
        workflows.filter(({ name }) => name !== FORK_RELEASE_WORKFLOW),
      ),
    ).toEqual([]);
  });

  it("builds fork releases without telemetry keys or the published-build marker", async () => {
    const contents = await readFile(
      path.join(workflowsDirectory, FORK_RELEASE_WORKFLOW),
      "utf8",
    );

    // AO_PUBLISHED_BUILD turns on Sentry; the others would bake in a key.
    expect(contents).not.toMatch(/AO_PUBLISHED_BUILD|SENTRY|POSTHOG/);
  });

  it("finds the sign-in client the app ships when the repository variable is not set", async () => {
    const contents = await readFile(
      path.join(workflowsDirectory, FORK_RELEASE_WORKFLOW),
      "utf8",
    );
    const script = stepRunScript(contents, "Resolve WorkOS client");
    const dir = await mkdtemp(path.join(tmpdir(), "fork-release-client-"));
    try {
      // A fake git: `git show <sha>:<path>` prints that file from this checkout, edited by $EDIT.
      await writeFile(path.join(dir, "git"), '#!/bin/sh\nsed "$EDIT" "${2#*:}"\n');
      await chmod(path.join(dir, "git"), 0o755);
      const resolveWith = async (variable: string, edit = "") => {
        const output = path.join(dir, "output");
        await writeFile(output, "");
        const { code, stdout } = await execFileAsync("bash", ["-c", script], {
          cwd: repositoryRoot,
          env: {
            ...process.env,
            PATH: `${dir}:${process.env.PATH}`,
            EDIT: edit,
            GITHUB_OUTPUT: output,
            SHA: "HEAD",
            VAR_CLIENT_ID: variable,
          },
        }).then(
          (done) => ({ code: 0, stdout: done.stdout }),
          (error: { code: number; stdout: string }) => error,
        );
        return { code, stdout, output: await readFile(output, "utf8") };
      };

      const shipped = await resolveWith("");
      expect(shipped).toMatchObject({ code: 0, stdout: "" });
      // The command line's own default signs in to the same environment as the app.
      const login = await readFile(path.join(repositoryRoot, "backend/internal/cli/login.go"), "utf8");
      expect(login).toContain(`"${shipped.output.replace(/^client-id=|\n$/g, "")}"`);

      expect(await resolveWith("client_variable1")).toEqual({
        code: 0,
        stdout: "",
        output: "client-id=client_variable1\n",
      });

      const refused = { code: 1, stdout: "::error::Could not resolve a WorkOS client id.\n", output: "" };
      expect(await resolveWith("", 's/"client_/"other_/')).toEqual(refused);
      // Two candidates: it must not pick one.
      expect(await resolveWith("", '/"client_/p')).toEqual(refused);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  it("checks for an existing release or draft in the publish job, before creating one", async () => {
    const contents = await readFile(
      path.join(workflowsDirectory, FORK_RELEASE_WORKFLOW),
      "utf8",
    );
    const publishJob = contents.slice(contents.indexOf("\n  publish:\n"));
    const guard = publishJob.indexOf("- name: Refuse a tag that already has a release or draft");
    expect(guard).toBeGreaterThan(0);
    // The publish job is the only one whose token can see drafts.
    expect(publishJob.indexOf("contents: write")).toBeLessThan(guard);
    expect(guard).toBeLessThan(publishJob.indexOf("gh release create"));

    const script = stepRunScript(contents, "Refuse a tag that already has a release or draft");
    const dir = await mkdtemp(path.join(tmpdir(), "fork-release-guard-"));
    try {
      // A fake gh that answers the releases listing with FAKE_RELEASES (TSV rows,
      // as the step's --jq produces) and records how it was called.
      await writeFile(
        path.join(dir, "gh"),
        '#!/bin/sh\nprintf "%s\\n" "$*" > "$GH_ARGS"\nprintf "%b" "$FAKE_RELEASES"\n',
      );
      await chmod(path.join(dir, "gh"), 0o755);
      const guardWith = async (releases: string) => {
        try {
          const { stdout } = await execFileAsync("bash", ["-c", script], {
            env: {
              ...process.env,
              PATH: `${dir}:${process.env.PATH}`,
              GH_ARGS: path.join(dir, "args"),
              GH_REPO: "AronPerez/agent-orchestrator",
              TAG: "v0.15.3-fork.1",
              FAKE_RELEASES: releases,
            },
          });
          return { code: 0, out: stdout };
        } catch (error) {
          const failed = error as { code: number; stdout: string };
          return { code: failed.code, out: failed.stdout };
        }
      };

      expect((await guardWith("")).code).toBe(0);
      expect((await guardWith("v0.15.3-fork.10\\tpublished\\thttps://x/10\\n")).code).toBe(0);
      const draft = await guardWith("v0.15.3-fork.1\\tdraft\\thttps://x/untagged-1\\n");
      expect(draft.code).toBe(1);
      expect(draft.out).toContain("already has a release or draft");
      expect(draft.out).toContain("https://x/untagged-1");
      expect((await guardWith("v0.15.3-fork.1\\tpublished\\thttps://x/1\\n")).code).toBe(1);
      // It lists every release, drafts included, across pages.
      expect(await readFile(path.join(dir, "args"), "utf8")).toMatch(
        /^api repos\/AronPerez\/agent-orchestrator\/releases\?per_page=100 --paginate --jq /,
      );
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  // By default a group keeps one pending run, so a release published while one waits is dropped.
  it.each(["fork-image.yml", "fork-packages.yml"])("queues every release in %s", async (name) => {
    const contents = await readFile(path.join(workflowsDirectory, name), "utf8");

    expect(contents).toMatch(/^concurrency:\n {2}group: .+\n {2}queue: max\n {2}cancel-in-progress: false$/m);
  });

  it("publishes a host image only for a published release, moving latest only for the latest one", async () => {
    const contents = await readFile(path.join(workflowsDirectory, "fork-image.yml"), "utf8");

    // Published releases only, no new secret, and a pull request never logs in.
    expect(contents).toMatch(/^ {2}release:\n {4}types: \[published\]$/m);
    expect(contents).not.toContain("secrets.");
    expect(contents.match(/docker login/g)).toHaveLength(2);
    expect(contents).toMatch(/- name: Push by digest\n {8}if: github\.event_name != 'pull_request'/);
    expect(contents).toMatch(/needs: \[resolve, build\]\n {4}if: github\.event_name != 'pull_request'/);

    const script = stepRunScript(contents, "Resolve the published release");
    const dir = await mkdtemp(path.join(tmpdir(), "fork-image-resolve-"));
    try {
      // A fake gh: v0.15.3-fork.2 is latest, fork.1 is older, fork.3 is a draft
      // (404 by tag) and fork.4 a prerelease.
      await writeFile(
        path.join(dir, "gh"),
        `#!/bin/sh
case "$2" in
  */releases/latest) echo v0.15.3-fork.2 ;;
  */releases/tags/v0.15.3-fork.3) exit 1 ;;
  */releases/tags/v0.15.3-fork.4) echo false ;;
  */releases/tags/*) echo true ;;
  */commits/*) echo 152ed25c866fabaeec028f6aecf7706ec22cc55d ;;
esac
`,
      );
      await chmod(path.join(dir, "gh"), 0o755);
      const resolveWith = async (event: string, tag: string) => {
        const output = path.join(dir, "output");
        await writeFile(output, "");
        try {
          await execFileAsync("bash", ["-c", script], {
            env: {
              ...process.env,
              PATH: `${dir}:${process.env.PATH}`,
              GH_REPO: "AronPerez/agent-orchestrator",
              GITHUB_OUTPUT: output,
              EVENT: event,
              TAG: tag,
            },
          });
        } catch {
          return "refused";
        }
        return await readFile(output, "utf8");
      };

      expect(await resolveWith("release", "v0.15.3-fork.2")).toContain("version=0.15.3-fork.2\n");
      expect(await resolveWith("release", "v0.15.3-fork.2")).toContain("latest=true\n");
      expect(await resolveWith("workflow_dispatch", "v0.15.3-fork.1")).toContain("latest=false\n");
      expect(await resolveWith("pull_request", "")).toContain("tag=v0.15.3-fork.2\n");
      expect(await resolveWith("workflow_dispatch", "v0.15.3-fork.3")).toBe("refused");
      expect(await resolveWith("workflow_dispatch", "v0.15.3-fork.4")).toBe("refused");
      expect(await resolveWith("workflow_dispatch", "v0.15.3")).toBe("refused");
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  it("lets the fork release workflow create only a gated draft release", async () => {
    const contents = await readFile(
      path.join(workflowsDirectory, FORK_RELEASE_WORKFLOW),
      "utf8",
    );

    // Only "creates a release" and "has write access" trip the blanket rule:
    // no tag pushes, no forge publish, no gh api/curl release mutations.
    expect(
      findReleaseMutationViolations([{ name: FORK_RELEASE_WORKFLOW, contents }])
        .map((violation) => violation.slice(FORK_RELEASE_WORKFLOW.length + 2))
        .sort(),
    ).toEqual([...FORK_RELEASE_EXEMPT_PATTERNS].sort());

    // Exactly one release command, and it creates a draft on the pushed tag.
    expect(contents.match(/gh release (?:create|upload|edit|delete|publish)\b/g)).toEqual([
      "gh release create",
    ]);
    expect(contents).toContain('gh release create "$TAG"');
    expect(contents).toMatch(/args=\(--draft --verify-tag /);
    expect(contents).not.toMatch(/--draft=false|make_latest|--latest\b|--prerelease=false/);

    // Read-only by default; write only in the publish job; fork repo only.
    expect(contents).toMatch(/^permissions:\s*\n\s*contents:\s*read/m);
    expect(contents.match(/contents:\s*write/g)).toHaveLength(1);
    expect(contents).toContain("if: github.repository == 'AronPerez/agent-orchestrator'");
    expect(contents).toContain(
      "if: needs.prepare.outputs.publish == 'true' && needs.prepare.outputs.sign-mac == 'true' && needs.assemble.outputs.mac-signed == 'true'",
    );

    // Releases come from fork tags on develop; a dispatch is always a dry run.
    expect(contents).toContain('- "v[0-9]+.[0-9]+.[0-9]+-fork.[0-9]+"');
    expect(contents).toContain('git merge-base --is-ancestor "$sha" origin/develop');
    expect(contents).toMatch(/tag=""\s*\n\s*version="\$INPUT_VERSION"[\s\S]*?publish=false/);

    // Never ship macOS unsigned: all six Apple secrets are required unless a
    // dry run asked to skip signing.
    for (const secret of [
      "CSC_LINK",
      "CSC_KEY_PASSWORD",
      "APPLE_SIGNING_IDENTITY",
      "APPLE_API_KEY_BASE64",
      "APPLE_API_KEY_ID",
      "APPLE_API_ISSUER",
    ]) {
      expect(contents).toContain(`HAS_${secret}: \${{ secrets.${secret} != '' }}`);
    }
  });

  it("recognizes multiline mutations without rejecting allowed workflows", () => {
    const forbidden = [
      {
        name: "multiline-gh-api.yml",
        contents: String.raw`gh api \
          --method DELETE \
          repos/o/r/releases/123`,
      },
      {
        name: "multiline-curl.yml",
        contents: String.raw`curl \
          -X POST \
          https://api.github.com/repos/o/r/releases`,
      },
      {
        name: "write-enabled-release.yml",
        contents: "name: Release publisher\npermissions:\n  contents: write\n",
      },
      {
        name: "direct-tag-publisher.yml",
        contents:
          "permissions: { contents: write }\nrun: git tag v1.2.3 && git push origin v1.2.3\n",
      },
      {
        name: "tag-ref-publisher.yml",
        contents:
          "permissions: { contents: write }\nrun: git push origin HEAD:refs/tags/v1.2.3\n",
      },
      {
        name: "annotated-tag-publisher.yml",
        contents:
          'permissions: { contents: write }\nrun: git tag -m "release" v1.2.3 && git push origin --follow-tags\n',
      },
      {
        name: "combined-annotated-tag-publisher.yml",
        contents:
          'permissions: { contents: write }\nrun: git tag -am "release" v1.2.3 && git push origin --follow-tags\n',
      },
      {
        name: "flow-write-release.yml",
        contents: "name: Release publisher\npermissions: { contents: write }\n",
      },
    ];
    const allowed = [
      {
        name: "release-monitor.yml",
        contents: String.raw`permissions:
  contents: read
run: |
  gh api \
    repos/o/r/releases/latest
  curl \
    -X GET \
    https://api.github.com/repos/o/r/releases/latest
  gh release view v1.2.3`,
      },
      {
        name: "unrelated-write.yml",
        contents:
          "name: Label issue\npermissions:\n  contents: write\nrun: gh api -X POST repos/o/r/issues/1/labels\n",
      },
      {
        name: "unrelated-git-push.yml",
        contents:
          "permissions: { contents: write }\nrun: |\n  git tag --list\n  git push origin HEAD:automation-results\n",
      },
    ];

    for (const workflow of forbidden) {
      expect(findReleaseMutationViolations([workflow])).not.toEqual([]);
    }
    expect(findReleaseMutationViolations(allowed)).toEqual([]);
  });

  it("keeps the conductor artifact builder dispatchable and read-only", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain("workflow_dispatch:");
    expect(contents).toMatch(/permissions:\s*\n\s*contents:\s*read/);
    expect(contents).not.toContain("contents: write");
    expect(contents).not.toContain("${{ secrets.");
    expect(contents).not.toMatch(
      /(?:gh release|electron-forge publish|npm run publish)/,
    );
  });

  it("requires the WorkOS client ID for unsigned artifacts", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain(
      "VITE_WORKOS_CLIENT_ID: ${{ vars.VITE_WORKOS_CLIENT_ID }}",
    );
    expect(contents).toContain(
      "Repository variable VITE_WORKOS_CLIENT_ID is required",
    );
  });

  it("marks artifacts as published builds and hands Sentry source maps to the conductor", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain('AO_PUBLISHED_BUILD: "1"');
    expect(contents).toContain("name: sentry-sourcemaps-${{ matrix.platform }}");
    expect(contents).toContain("frontend/.vite/renderer/main_window/assets/*.js.map");
  });

  it("builds the Linux arm64 host package natively in every release build", async () => {
    const builder = await readFile(artifactBuilder, "utf8");
    const host = await readFile(path.join(workflowsDirectory, "linux-arm64-host.yml"), "utf8");

    expect(builder).toContain("uses: ./.github/workflows/linux-arm64-host.yml");
    expect(builder).toContain("needs: [build, host-linux-arm64, host-packages]");
    expect(host).toContain("workflow_call:");
    expect(host).toContain("runs-on: ubuntu-24.04-arm");
    expect(host).toContain("FROM ubuntu:22.04@sha256:");
    expectAbiCheckFromWorkflowCommit(host);
    expect(host).toMatch(/permissions:\s*\n\s*contents:\s*read/);
    expect(host).not.toContain("${{ secrets.");
    // setup-self-hosted.sh downloads this exact asset name.
    expect(host).toContain("name: linux-arm64-host\n          path: frontend/dist-artifact/ao-host-linux-arm64.tar.gz");
    expect(host).toContain("name: digest-linux-arm64-host");
    expect(host).toContain("github.event.pull_request.number || github.run_id");
  });

  it("builds the macOS and Linux x64 host packages install.sh downloads in every release build", async () => {
    const builder = await readFile(artifactBuilder, "utf8");
    const host = await readFile(path.join(workflowsDirectory, "host-packages.yml"), "utf8");
    const arm64 = await readFile(path.join(workflowsDirectory, "linux-arm64-host.yml"), "utf8");

    expect(builder).toContain("uses: ./.github/workflows/host-packages.yml");
    expect(host).toContain("workflow_call:");
    expect(host).toMatch(/permissions:\s*\n\s*contents:\s*read/);
    // Unsigned here, like the app: the release conductor signs the macOS ones.
    expect(host).not.toContain("${{ secrets.");
    for (const [target, format] of [["darwin-arm64", "tar.gz"], ["darwin-x64", "tar.gz"], ["linux-x64", "tar.gz"], ["windows-x64", "zip"], ["windows-arm64", "zip"]]) {
      expect(host).toContain(`"target":"${target}","format":"${format}"`);
    }
    expect(host).toContain("FROM ubuntu:22.04@sha256:");
    expectAbiCheckFromWorkflowCommit(host);
    // The conductor stages artifacts/<target>-host/ao-host-<target>.<format> and merges digest-* fragments.
    expect(host).toContain("name: ${{ matrix.target }}-host\n          path: frontend/dist-artifact/ao-host-${{ matrix.target }}.${{ matrix.format }}");
    expect(host).toContain("name: digest-${{ matrix.target }}-host");
    // Every host package, linux-arm64 included, is installed with scripts/install.sh in CI.
    expect(host).toContain('bash scripts/install.test.sh "frontend/dist-host/ao-host-$TARGET.tar.gz"');
    expect(host).toContain('pwsh -NoProfile -File scripts/install.test.ps1 "frontend/dist-host/ao-host-$env:TARGET.zip"');
    expect(arm64).toContain("bash scripts/install.test.sh frontend/dist-host/ao-host-linux-arm64.tar.gz");
    expect(host).toContain("github.event.pull_request.number || github.run_id");
  });

  it("takes Teams for stable builds only from the VITE_AO_TEAMS repository variable", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain("VITE_AO_TEAMS: ${{ vars.VITE_AO_TEAMS }}");
    // Never forced on in the workflow itself: stable gets Teams only when
    // someone sets the variable.
    expect(contents).not.toMatch(/VITE_AO_TEAMS:\s*["']?on\b/);
  });

  it("installs the pinned private browser engine via ephemeral github.token and verifies the bundle", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toMatch(/permissions:\s*\n\s*contents:\s*read\s*\n\s*packages:\s*read/);
    expect(contents).not.toContain("${{ secrets.");
    expect(contents).toContain("NODE_AUTH_TOKEN: ${{ github.token }}");
    // Stages into an isolated temp prefix with --ignore-scripts so npm never mutates
    // frontend's node_modules tree or trips on electron/node-gyp git deps.
    expect(contents).toContain('cp browser-engine/package.json browser-engine/package-lock.json "$TMP_ENGINE/"');
    expect(contents).toContain(
      '(cd "$TMP_ENGINE" && NPM_CONFIG_USERCONFIG="$USERCONFIG_PATH" npm ci --ignore-scripts)',
    );
    expect(contents).not.toMatch(/npm install[^\n]*browser-engine/);
    // Uses a temporary .npmrc + staging dir with literal token env reference and Windows cygpath support.
    expect(contents).toContain('NPMRC_FILE="$(mktemp "${RUNNER_TEMP}/ao-engine-XXXXXX.npmrc")"');
    expect(contents).toContain('TMP_ENGINE="$(mktemp -d "${RUNNER_TEMP}/ao-engine-stage-XXXXXX")"');
    expect(contents).toContain("trap 'rm -rf \"$NPMRC_FILE\" \"$TMP_ENGINE\"' EXIT");
    expect(contents).toContain('chmod 600 "$NPMRC_FILE"');
    expect(contents).toContain("//npm.pkg.github.com/:_authToken=${NODE_AUTH_TOKEN}");
    expect(contents).toContain('cygpath -w "$NPMRC_FILE"');
    expect(contents).toContain('cygpath -w "$TMP_ENGINE"');
    expect(contents).toContain('STAGED_DIR="$PREFIX_PATH" node -e');
    expect(contents).toContain("if [ ! -d node_modules/@orchestratorinc/browser-engine ]; then");
    // Fails closed on official OrchestratorInc releases, falls back with warning on forks.
    expect(contents).toContain('if [ "${GITHUB_REPOSITORY:-}" = "OrchestratorInc/agent-orchestrator" ]; then');
    expect(contents).toContain("::error::Failed to install @orchestratorinc/browser-engine for official release build.");
    expect(contents).toContain("::warning::Could not install @orchestratorinc/browser-engine;");
    expect(contents).toContain('echo "AO_REQUIRE_PRIVATE_BROWSER_ENGINE=1" >> "$GITHUB_ENV"');
    // Post-make verification step asserts hoisted runtime and non-stub worker.
    expect(contents).toContain("name: Verify private browser engine bundle");
    // A renamed script would silently skip the engine in official builds.
    expect(contents).toContain("if: hashFiles('frontend/scripts/resolve-browser-engine.mjs') != ''");
    await expect(stat(path.join(repositoryRoot, "frontend/scripts/resolve-browser-engine.mjs"))).resolves.toBeTruthy();
    expect(contents).toContain("if: env.AO_REQUIRE_PRIVATE_BROWSER_ENGINE == '1'");
    expect(contents).toContain("node_modules/quickjs-emscripten");
    expect(contents).toContain(
      "node_modules/@jitl/quickjs-wasmfile-release-sync/dist/emscripten-module.wasm",
    );
    expect(contents).toContain('.vite/build/browser-repl-worker.js');
    expect(contents).toContain("20000");
    expect(contents).toContain("BROWSER_ENGINE_UNAVAILABLE");
    expect(contents).toContain("sourcesContent");
  });

  it("locks the private browser engine and every package it pulls in", async () => {
    const engineDir = path.join(repositoryRoot, "frontend/browser-engine");
    const manifest = JSON.parse(await readFile(path.join(engineDir, "package.json"), "utf8"));
    const lock = JSON.parse(await readFile(path.join(engineDir, "package-lock.json"), "utf8"));
    const pinned = manifest.dependencies["@orchestratorinc/browser-engine"];
    const { "": root, ...packages } = lock.packages as Record<string, Record<string, unknown>>;

    expect(pinned).toMatch(/^\d+\.\d+\.\d+$/);
    expect(root!.dependencies).toEqual(manifest.dependencies);
    expect(packages["node_modules/@orchestratorinc/browser-engine"]?.version).toBe(pinned);
    for (const [name, entry] of Object.entries(packages)) {
      expect(entry.integrity, name).toMatch(/^sha512-/);
      expect(entry.resolved, name).toMatch(/^https:\/\/(registry\.npmjs\.org|npm\.pkg\.github\.com)\//);
    }
  });

  it("only runs maker-zip on macOS in the unsigned artifact builder", async () => {
    const contents = await readFile(artifactBuilder, "utf8");

    expect(contents).toContain("npm run make -- --targets @electron-forge/maker-zip");
  });

  it("keeps Linux release and benchmark runners off retired ubuntu-22.04 while holding the 22.04 build container and ABI check", async () => {
    const workflows = await readWorkflows();
    for (const { name, contents } of workflows) {
      // The fork retains its current release runners until a container build is verified.
      if (name === FORK_RELEASE_WORKFLOW) continue;
      expect(contents, `${name} names the retired ubuntu-22.04 runner (comments count too)`).not.toMatch(/(?<![\w-])ubuntu-22\.04(?:-arm)?(?![\w-])/);
    }

    const builder = await readFile(artifactBuilder, "utf8");
    expect(builder).toContain('{"os":"ubuntu-24.04","platform":"linux-x64","artifact":"linux"}');
    expect(builder).toContain("FROM ubuntu:22.04@sha256:");
    expectAbiCheckFromWorkflowCommit(builder);
  });
});
