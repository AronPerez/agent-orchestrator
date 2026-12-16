// Signed macOS builds and the Homebrew tap update run in the GitHub
// environment fork-release, which holds their secrets and waits for the
// maintainer's approval (RELEASING.md, "One-time setup: Apple signing secrets").
import { execFile } from "node:child_process";
import { chmod, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import { describe, expect, it } from "vitest";

const repositoryRoot = path.resolve(import.meta.dirname, "..");
const execFileAsync = promisify(execFile);
const secretNames = [
  "CSC_LINK",
  "CSC_KEY_PASSWORD",
  "APPLE_API_KEY_BASE64",
  "APPLE_API_KEY_ID",
  "APPLE_API_ISSUER",
  "APPLE_SIGNING_IDENTITY",
  "HOMEBREW_TAP_DEPLOY_KEY",
];
const anyName = secretNames.join("|");
// secrets.NAME or secrets['NAME'], not the bare name: the signing action has
// inputs and variables with the same words.
const readsReleaseSecret = new RegExp(`secrets(?:\\.(?:${anyName})\\b|\\[\\s*['"](?:${anyName})['"]\\s*\\])`);
// `environment: fork-release`, or `environment:` with fork-release in the
// `name:` on the next line.
const namesReleaseEnvironment = /^\s*environment:(?:[^\n]*fork-release|[^\S\n]*\n\s*name:[^\n]*fork-release)/m;
const signingWorkflows = [".github/workflows/fork-packages.yml", ".github/workflows/fork-release.yml"];

async function read(file: string) {
  return readFile(path.join(repositoryRoot, file), "utf8");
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

// Each job's text, by job id.
function jobs(workflow: string): Record<string, string> {
  const body = workflow.slice(workflow.indexOf("\njobs:\n") + "\njobs:\n".length);
  return Object.fromEntries(body.split(/^(?= {2}[\w-]+:$)/m).map((job) => [job.slice(2, job.indexOf(":")), job]));
}

// Every `uses:` in this text, and in the local actions it uses.
async function actionsUsed(text: string): Promise<string[]> {
  const used = [...text.matchAll(/^\s*(?:- )?uses: (\S+)/gm)].map((match) => match[1]);
  const local = used.filter((ref) => ref.startsWith("./"));
  const nested = await Promise.all(local.map(async (ref) => actionsUsed(await read(path.join(ref, "action.yml")))));
  return [...used, ...nested.flat()];
}

describe("fork-release environment", () => {
  it("reads secrets in fork-release.yml only in the macos job, which runs in fork-release when it signs", async () => {
    const workflow = await read(".github/workflows/fork-release.yml");
    const byJob = jobs(workflow);
    expect(Object.keys(byJob).filter((name) => byJob[name].includes("secrets."))).toEqual(["macos"]);
    expect(workflow.match(/secrets\./g)).toHaveLength(byJob.macos.match(/secrets\./g)?.length ?? 0);
    // One environment, chosen by the signing mode; fork-unsigned has no secrets.
    expect(byJob.macos.split("\n").filter((line) => /^\s*environment:/.test(line))).toEqual(["    environment:"]);
    expect(byJob.macos).toContain(
      "    environment:\n      name: ${{ needs.prepare.outputs.sign-mac == 'true' && 'fork-release' || 'fork-unsigned' }}\n",
    );
  });

  it("runs the homebrew job of fork-packages.yml in fork-release", async () => {
    expect(jobs(await read(".github/workflows/fork-packages.yml")).homebrew).toMatch(/^ {4}environment: fork-release$/m);
  });

  it("names the release secrets and the fork-release environment in no other file under .github", async () => {
    const entries = await readdir(path.join(repositoryRoot, ".github"), { recursive: true, withFileTypes: true });
    const naming: string[] = [];
    const inEnvironment: string[] = [];
    for (const entry of entries.filter((item) => item.isFile())) {
      const file = path.relative(repositoryRoot, path.join(entry.parentPath, entry.name));
      const text = await read(file);
      if (readsReleaseSecret.test(text)) naming.push(file);
      if (namesReleaseEnvironment.test(text)) inEnvironment.push(file);
    }
    expect(naming.sort()).toEqual(signingWorkflows);
    expect(inEnvironment.sort()).toEqual(signingWorkflows);
  });

  it("signs a build only from a commit on develop", async () => {
    const script = stepRunScript(await read(".github/workflows/fork-release.yml"), "Resolve version, commit and mode");
    const dir = await mkdtemp(path.join(tmpdir(), "fork-release-environment-"));
    // No global or system config, so Git never signs with the user's key.
    const gitEnv = {
      ...process.env,
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_AUTHOR_NAME: "Test",
      GIT_AUTHOR_EMAIL: "test@example.invalid",
      GIT_COMMITTER_NAME: "Test",
      GIT_COMMITTER_EMAIL: "test@example.invalid",
    };
    const git = async (...args: string[]) =>
      (await execFileAsync("git", ["-c", "commit.gpgsign=false", ...args], { cwd: dir, env: gitEnv })).stdout.trim();
    try {
      // origin/develop has the first commit; the branch "other" has one more.
      await git("init", "-q", "-b", "other");
      await mkdir(path.join(dir, "frontend"));
      await writeFile(path.join(dir, "frontend", "package.json"), '{ "version": "0.15.3" }\n');
      await git("add", ".");
      await git("commit", "-q", "-m", "first");
      const onDevelop = await git("rev-parse", "HEAD");
      await git("commit", "-q", "--allow-empty", "-m", "second");
      const elsewhere = await git("rev-parse", "HEAD");
      await git("update-ref", "refs/remotes/origin/develop", onDevelop);
      await git("update-ref", "refs/tags/v0.15.3-fork.1", onDevelop);
      await git("update-ref", "refs/tags/v0.15.3-fork.2", elsewhere);
      // A gh that finds no published release and no earlier fork release.
      await mkdir(path.join(dir, "bin"));
      await writeFile(path.join(dir, "bin", "gh"), '#!/bin/sh\n[ "$1" = release ] && exit 1\nexit 0\n');
      await chmod(path.join(dir, "bin", "gh"), 0o755);

      const resolve = async (inputs: Record<string, string>) => {
        const output = path.join(dir, "output");
        await writeFile(output, "");
        try {
          const { stdout } = await execFileAsync("bash", ["-c", script], {
            cwd: dir,
            env: {
              ...gitEnv,
              PATH: `${path.join(dir, "bin")}:${process.env.PATH}`,
              GITHUB_OUTPUT: output,
              GITHUB_STEP_SUMMARY: path.join(dir, "summary"),
              GITHUB_REPOSITORY: "AronPerez/agent-orchestrator",
              EVENT: "workflow_dispatch",
              REF_NAME: "",
              INPUT_REF: "",
              INPUT_VERSION: "0.15.3-fork.1",
              SKIP_MAC_SIGNING: "false",
              ...inputs,
            },
          });
          return { code: 0, out: stdout + (await readFile(output, "utf8")) };
        } catch (error) {
          const failed = error as { code: number; stdout: string };
          return { code: failed.code, out: failed.stdout };
        }
      };

      const signed = await resolve({ INPUT_REF: "develop" });
      expect(signed.code).toBe(0);
      expect(signed.out).toContain(`sha=${onDevelop}\n`);
      expect(signed.out).toContain("sign-mac=true\n");

      const refused = await resolve({ INPUT_REF: "other" });
      expect(refused.code).toBe(1);
      expect(refused.out).toContain(`${elsewhere} is not on develop`);

      const unsigned = await resolve({ INPUT_REF: "other", SKIP_MAC_SIGNING: "true" });
      expect(unsigned.code).toBe(0);
      expect(unsigned.out).toContain(`sha=${elsewhere}\n`);
      expect(unsigned.out).toContain("sign-mac=false\n");

      const tag = await resolve({ EVENT: "push", REF_NAME: "v0.15.3-fork.1" });
      expect(tag.code).toBe(0);
      expect(tag.out).toContain("publish=true\n");
      expect((await resolve({ EVENT: "push", REF_NAME: "v0.15.3-fork.2" })).code).toBe(1);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  it("pins every action outside actions/ that a signing job uses to a commit", async () => {
    const used = [
      ...(await actionsUsed(jobs(await read(".github/workflows/fork-release.yml")).macos)),
      ...(await actionsUsed(jobs(await read(".github/workflows/fork-packages.yml")).homebrew)),
    ];
    const outside = used.filter((ref) => !ref.startsWith("actions/") && !ref.startsWith("./"));
    // The signing action's certificate import is one of them.
    expect(outside.length).toBeGreaterThan(0);
    for (const ref of outside) expect(ref).toMatch(/^[\w.-]+\/[\w./-]+@[0-9a-f]{40}$/);
  });

  it("stores each secret in fork-release and checks the environment before deleting copies at repository level", async () => {
    const guide = await read("RELEASING.md");
    const sets = guide.split("\n").filter((line) => /gh secret set [A-Z]/.test(line));
    expect(sets.map((line) => line.match(/gh secret set (\w+)/)?.[1]).sort()).toEqual([...secretNames].sort());
    for (const line of sets) expect(line).toContain("--env fork-release");
    const removal = guide.match(/for name in ([A-Z0-9_ ]+); do\n\s*gh secret delete "\$name" -R AronPerez\/agent-orchestrator\n/);
    expect(removal?.[1].split(" ").sort()).toEqual([...secretNames].sort());
    // In the same section, the environment's list comes before the first delete,
    // in a block of its own.
    const firstDelete = guide.indexOf("gh secret delete");
    const beforeDelete = guide.slice(guide.lastIndexOf("\n## ", firstDelete), firstDelete);
    const check = beforeDelete.indexOf("gh secret list --env fork-release");
    expect(check).toBeGreaterThan(-1);
    expect(beforeDelete.slice(check)).toContain("```\n");
  });
});
