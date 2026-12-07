// The Homebrew cask automation (RELEASING.md, "Homebrew"). Each workflow step's
// shell runs exactly as written, against fake gh, git and ssh commands.
import { execFile } from "node:child_process";
import { chmod, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

const repositoryRoot = path.resolve(import.meta.dirname, "..");
const renderScript = path.join(repositoryRoot, "scripts", "render-homebrew-cask.sh");
const execFileAsync = promisify(execFile);
const version = "0.15.3-fork.2";
const arm = "a".repeat(64);
const intel = "b".repeat(64);
const sums = [
  `${"c".repeat(64)}  agent-orchestrator-darwin-arm64.zip`,
  `${arm}  Orchestrator-darwin-arm64-${version}.zip`,
  `${intel}  Orchestrator-darwin-x64-${version}.zip`,
  "",
].join("\n");

async function readWorkflow() {
  return readFile(path.join(repositoryRoot, ".github", "workflows", "fork-packages.yml"), "utf8");
}

// The `run: |` body of the step with this name, dedented.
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

let dir: string;
beforeEach(async () => {
  dir = await mkdtemp(path.join(tmpdir(), "fork-packages-"));
});
afterEach(async () => {
  await rm(dir, { recursive: true, force: true });
});

async function fake(name: string, body: string) {
  await mkdir(path.join(dir, "bin"), { recursive: true });
  await writeFile(path.join(dir, "bin", name), `#!/bin/sh\n${body}\n`);
  await chmod(path.join(dir, "bin", name), 0o755);
}

async function run(args: string[], env: Record<string, string> = {}, cwd = dir) {
  try {
    const { stdout } = await execFileAsync("bash", args, {
      cwd,
      env: { ...process.env, PATH: `${path.join(dir, "bin")}:${process.env.PATH}`, ...env },
    });
    return { code: 0, out: stdout };
  } catch (error) {
    const failed = error as { code: number; stdout: string; stderr: string };
    return { code: failed.code, out: failed.stdout + failed.stderr };
  }
}

describe("render-homebrew-cask.sh", () => {
  async function render(forVersion: string, checksums: string) {
    await writeFile(path.join(dir, "SHA256SUMS"), checksums);
    return run([renderScript, forVersion, path.join(dir, "SHA256SUMS")]);
  }

  it("pins the versioned zip of each architecture", async () => {
    const { code, out } = await render(version, sums);
    expect(code).toBe(0);
    expect(out).toContain('cask "agent-orchestrator-fork" do');
    expect(out).toContain(`version "${version}"`);
    expect(out).toContain(`sha256 arm:   "${arm}",\n         intel: "${intel}"`);
    expect(out).toContain(
      'url "https://github.com/AronPerez/agent-orchestrator/releases/download/v#{version}/Orchestrator-darwin-#{arch}-#{version}.zip"',
    );
  });

  it("links ao, leaves updates to the app and refuses to sit beside upstream's cask", async () => {
    const { out } = await render(version, sums);
    expect(out).toContain('binary "#{appdir}/Agent Orchestrator.app/Contents/Resources/daemon/ao"');
    expect(out).toContain("auto_updates true");
    expect(out).toContain('conflicts_with cask: "agent-orchestrator"');
    // Uninstalling must never delete the user's sessions and database.
    expect(out).not.toContain(".ao");
  });

  it("fails without a checksum for both architectures", async () => {
    const result = await render(version, sums.replace(/.*darwin-x64.*\n/, ""));
    expect(result.code).not.toBe(0);
    expect(result.out).toContain(`Orchestrator-darwin-x64-${version}.zip`);
    expect(result.out).not.toContain("cask ");
  });

  it("refuses a version that is not a fork release", async () => {
    const result = await render("0.15.3", sums);
    expect(result.code).not.toBe(0);
    expect(result.out).toContain("is not X.Y.Z-fork.N");
  });
});

describe("fork packages workflow", () => {
  it("runs only for a published release or by hand, with read-only access", async () => {
    const contents = await readWorkflow();
    expect(contents).toMatch(/^on:\n {2}release:\n {4}types: \[published\]\n {2}workflow_dispatch:\n/m);
    expect(contents).toMatch(/^permissions:\s*\n\s*contents:\s*read/m);
    expect(contents).not.toMatch(/:\s*write\b/);
    expect(contents).toContain("github.repository == 'AronPerez/agent-orchestrator'");
    // The key is only in the environment of the one step that pushes.
    expect(contents.match(/\$\{\{ secrets\.HOMEBREW_TAP_DEPLOY_KEY \}\}/g)).toHaveLength(1);
  });

  it("publishes only the release GitHub calls latest", async () => {
    const script = stepRunScript(await readWorkflow(), "Resolve the published release");
    await fake("gh", 'printf "%s\\n" "$FAKE_LATEST"');
    const resolve = (tag: string, latest: string) =>
      run(["-c", script], {
        TAG: tag,
        FAKE_LATEST: latest,
        GH_REPO: "AronPerez/agent-orchestrator",
        GITHUB_ENV: path.join(dir, "github-env"),
      });

    expect((await resolve("v0.15.3-fork.2", "v0.15.3-fork.2")).code).toBe(0);
    expect(await readFile(path.join(dir, "github-env"), "utf8")).toBe("VERSION=0.15.3-fork.2\n");

    // An older release, a draft or a prerelease is never "latest".
    const older = await resolve("v0.15.3-fork.1", "v0.15.3-fork.2");
    expect(older.code).toBe(1);
    expect(older.out).toContain("is not the latest published release");
    expect((await resolve("v0.15.3", "v0.15.3")).code).toBe(1);
  });

  it("refuses checksums that disagree with GitHub's asset digests", async () => {
    const script = stepRunScript(await readWorkflow(), "Check the checksums against GitHub's digests");
    await writeFile(path.join(dir, "SHA256SUMS"), sums);
    await fake("gh", 'case "$*" in "release download"*) : ;; *) printf "%b" "$FAKE_ASSETS" ;; esac');
    const check = (assets: string) =>
      run(["-c", script], {
        TAG: `v${version}`,
        VERSION: version,
        FAKE_ASSETS: assets,
        GH_REPO: "AronPerez/agent-orchestrator",
      });
    const asset = (arch: string, sha: string) => `Orchestrator-darwin-${arch}-${version}.zip\\tsha256:${sha}\\n`;

    expect((await check(asset("arm64", arm) + asset("x64", intel))).code).toBe(0);
    const wrong = await check(asset("arm64", arm) + asset("x64", arm));
    expect(wrong.code).toBe(1);
    expect(wrong.out).toContain("darwin-x64");
    expect((await check(asset("arm64", arm))).code).toBe(1);
  });

  describe("pushing to the tap", () => {
    // Several lines like a real key, without a header the secret scan would flag.
    const key = "first-line\nnot-a-real-key-9f3a\nlast-line";

    async function push(changed: boolean) {
      const script = stepRunScript(await readWorkflow(), "Push the cask to the tap");
      const tap = path.join(dir, "tap");
      const temp = path.join(dir, "runner-temp");
      await mkdir(path.join(tap, "Casks"), { recursive: true });
      await mkdir(temp, { recursive: true });
      await fake("git", `echo "git $*" >> "$CALLS"\ncase "$*" in "diff --cached --quiet") exit ${changed ? 1 : 0} ;; esac`);
      await fake("gh", 'echo "ssh-ed25519 AAAAhostkey"');
      await fake("ssh-agent", 'if [ "$1" = "-s" ]; then echo "SSH_AUTH_SOCK=/dev/null; export SSH_AUTH_SOCK;"; else echo "agent-stopped" >> "$CALLS"; fi');
      await fake("ssh-add", 'grep -c "not-a-real-key-9f3a" | sed "s/^/key-lines-read=/" >> "$CALLS"');
      const result = await run(["-c", script], {
        TAP: tap,
        VERSION: version,
        RUNNER_TEMP: temp,
        HOME: temp,
        CALLS: path.join(dir, "calls"),
        HOMEBREW_TAP_DEPLOY_KEY: key,
      });
      return { ...result, calls: await readFile(path.join(dir, "calls"), "utf8") };
    }

    it("hands the key to ssh-agent in memory and never writes it to a file", async () => {
      const { code, calls } = await push(true);
      expect(code).toBe(0);
      expect(calls).toContain("key-lines-read=1");
      expect(calls).toContain("git push git@github.com:AronPerez/homebrew-tap.git HEAD");
      expect(calls).toContain("agent-stopped");
      const files = await readdir(dir, { recursive: true, withFileTypes: true });
      for (const file of files.filter((entry) => entry.isFile())) {
        const text = await readFile(path.join(file.parentPath, file.name), "utf8");
        // bin/ssh-add holds the marker it searches for, not the key.
        if (file.name !== "ssh-add") expect(text, file.name).not.toContain("not-a-real-key-9f3a");
      }
    });

    it("does nothing when the tap already has this cask", async () => {
      const { code, calls } = await push(false);
      expect(code).toBe(0);
      expect(calls).not.toContain("git push");
      expect(calls).not.toContain("key-lines-read");
    });
  });
});
