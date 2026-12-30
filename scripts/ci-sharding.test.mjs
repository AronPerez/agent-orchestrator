import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

// This fork keeps its own CI layout, so these checks describe this repository's
// workflows, not upstream's reusable ones.

const go = readFileSync(new URL('../.github/workflows/go.yml', import.meta.url), 'utf8');
const frontend = readFileSync(new URL('../.github/workflows/frontend.yml', import.meta.url), 'utf8');

function job(workflow, id) {
  const block = workflow.split(`\n  ${id}:\n`)[1];
  assert.ok(block, `missing job ${id}`);
  return block.split(/\n  [\w-]+:\n/)[0];
}

function runStep(block, name) {
  const rest = block.split(`      - name: ${name}\n`)[1];
  assert.ok(rest, `missing step ${name}`);
  const step = rest.split(/\n      - /)[0];
  const run = step.match(/^        run: (.*)$/m);
  assert.ok(run, `missing command for ${name}`);
  if (run[1] !== '|') return run[1];
  // The block ends at the first line indented less than its own.
  return step.slice(run.index + run[0].length + 1)
    .split(/\n(?!          |\n)/)[0]
    .split('\n').map(line => line.replace(/^          /, '')).join('\n').trim();
}

function execute(t, script, inventory, extraEnv = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'ao-ci-shards-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const capture = join(dir, 'calls.jsonl');
  const githubOutput = join(dir, 'github-output.txt');
  writeFileSync(capture, '');
  writeFileSync(githubOutput, '');
  const fakeGo = join(dir, 'go');
  writeFileSync(fakeGo, `#!/usr/bin/env node
const fs = require('node:fs');
const args = process.argv.slice(2);
if (args[0] === 'list' && args[1] === '-m') {
  process.stdout.write('example/backend\\n');
} else if (args[0] === 'list' || args.includes('-list')) {
  process.stdout.write(process.env.INVENTORY);
} else {
  fs.appendFileSync(process.env.CAPTURE, JSON.stringify(args) + '\\n');
}
`);
  chmodSync(fakeGo, 0o755);
  const result = spawnSync('bash', ['-e', '-o', 'pipefail', '-c', script], {
    encoding: 'utf8',
    env: {
      ...process.env,
      PATH: `${dir}:${process.env.PATH}`,
      CAPTURE: capture,
      INVENTORY: inventory,
      RUNNER_TEMP: dir,
      GITHUB_OUTPUT: githubOutput,
      ...extraEnv,
    },
  });
  const calls = readFileSync(capture, 'utf8').trim().split('\n').filter(Boolean).map(line => JSON.parse(line));
  return { result, calls, outputs: readFileSync(githubOutput, 'utf8') };
}

function assertRace(args) {
  assert.ok(args.includes('-race'));
  assert.ok(args.includes('-count=1'));
  assert.ok(args.some(arg => /^-timeout=\d+m$/.test(arg)));
}

const DEDICATED = ['example/backend/internal/storage/sqlite', 'example/backend/internal/service/chat', 'example/backend/internal/session_manager', 'example/backend/internal/storage/sqlite/store'];

// The packages backend-core leaves to a race job of their own.
function dedicatedPackages() {
  return [...runStep(job(go, 'backend-core'), 'Test').matchAll(/-e '\/(internal\/[\w\/]+)\$'/g)].map(match => `./${match[1]}`);
}

test('backend-core runs every non-dedicated package exactly once', t => {
  const core = Array.from({ length: 7 }, (_, i) => `example/backend/internal/pkg${i}`);
  const { result, calls } = execute(t, runStep(job(go, 'backend-core'), 'Test'), [...core, ...DEDICATED].join('\n') + '\n');
  assert.equal(result.status, 0, result.stderr);
  assert.equal(calls.length, 1);
  assertRace(calls[0]);
  assert.deepEqual(calls[0].filter(arg => arg.startsWith('example/')), core);
});

test('an empty core selection fails rather than falsely passes', t => {
  const { result, calls } = execute(t, runStep(job(go, 'backend-core'), 'Test'), '');
  assert.notEqual(result.status, 0);
  assert.equal(calls.length, 0);
});

test('each package backend-core leaves out has exactly one race job, which build-test gates', () => {
  const raced = [
    ['chat-race', 'Test chat'],
    ['session-store-race', 'Test session manager and SQLite store'],
    ['sqlite-race', 'Test SQLite shard'],
  ].flatMap(([id, step]) => {
    assert.match(job(go, 'build-test'), new RegExp(`needs\\.${id}\\.result \\}\\}' = success`));
    return [...new Set(runStep(job(go, id), step).match(/(?<=\s)\.\/internal\/[\w\/]+/g))];
  });
  const excluded = dedicatedPackages();
  assert.equal(excluded.length, 4);
  assert.deepEqual(raced.sort(), excluded.sort());
});

test('the sqlite shards run every SQLite test exactly once, and an empty one fails', t => {
  const block = job(go, 'sqlite-race');
  assert.match(block, /shard: \[0, 1, 2, 3\]/);
  const names = [...Array.from({ length: 9 }, (_, i) => `TestCase${i}`), 'ExampleStore', 'FuzzDecode'];
  const script = shard => runStep(block, 'Test SQLite shard').replaceAll('${{ matrix.shard }}', String(shard));
  const patterns = [0, 1, 2, 3].map(shard => {
    const { result, calls } = execute(t, script(shard), [...names, 'BenchmarkIgnored'].join('\n') + '\n');
    assert.equal(result.status, 0, result.stderr);
    assert.equal(calls.length, 1);
    assertRace(calls[0]);
    return new RegExp(calls[0][calls[0].indexOf('-run') + 1]);
  });
  for (const name of [...names, 'BenchmarkIgnored']) {
    assert.equal(patterns.filter(pattern => pattern.test(name)).length, name.startsWith('Benchmark') ? 0 : 1, name);
  }
  assert.notEqual(execute(t, script(0), '').result.status, 0);
});

// The script needs bash 4, which macOS does not ship.
const noMapfile = spawnSync('bash', ['-c', 'type mapfile']).status !== 0 && 'bash has no mapfile';

test('go-test-parallel.sh runs every test of every package exactly once', { skip: noMapfile }, t => {
  const dir = mkdtempSync(join(tmpdir(), 'ao-go-parallel-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const capture = join(dir, 'runs.jsonl');
  writeFileSync(capture, '');
  const tests = { sqlite: [...Array.from({ length: 9 }, (_, i) => `TestCase${i}`), 'ExampleStore', 'FuzzDecode'], chat: ['TestOnly'] };
  const fakeTest = join(dir, 'fake-test');
  writeFileSync(fakeTest, `#!/usr/bin/env node
const fs = require('node:fs');
const path = require('node:path');
const name = path.basename(process.argv[1], '.test');
const args = process.argv.slice(2);
if (args[0] === '-test.list') {
  process.stdout.write([...JSON.parse(process.env.TESTS)[name], 'BenchmarkIgnored'].join('\\n') + '\\n');
} else {
  fs.appendFileSync(process.env.CAPTURE, JSON.stringify({ name, run: args[args.indexOf('-test.run') + 1] }) + '\\n');
}
`);
  writeFileSync(join(dir, 'go'), `#!/usr/bin/env node
const fs = require('node:fs');
const path = require('node:path');
const args = process.argv.slice(2);
if (args[0] === 'list') {
  process.stdout.write(process.env.PKGDIR + '\\n');
} else {
  if (!args.includes('-race')) process.exit(2);
  const out = args[args.indexOf('-o') + 1];
  for (const pkg of args.filter(arg => arg.startsWith('./'))) {
    const bin = path.join(out, path.basename(pkg) + '.test');
    fs.copyFileSync(${JSON.stringify(fakeTest)}, bin);
    fs.chmodSync(bin, 0o755);
  }
}
`);
  chmodSync(join(dir, 'go'), 0o755);
  const script = fileURLToPath(new URL('../.github/scripts/go-test-parallel.sh', import.meta.url));
  const result = spawnSync('bash', [script, '3', './internal/storage/sqlite', './internal/service/chat'], {
    encoding: 'utf8',
    env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, CAPTURE: capture, PKGDIR: dir, TESTS: JSON.stringify(tests) },
  });
  assert.equal(result.status, 0, result.stderr);
  const runs = readFileSync(capture, 'utf8').trim().split('\n').map(line => JSON.parse(line));
  for (const [name, names] of Object.entries(tests)) {
    const patterns = runs.filter(run => run.name === name).map(run => new RegExp(run.run));
    for (const test of [...names, 'BenchmarkIgnored']) {
      assert.equal(patterns.filter(pattern => pattern.test(test)).length, test.startsWith('Benchmark') ? 0 : 1, `${name} ${test}`);
    }
  }
});

test('the frontend job checks the CI script tests and runs the whole vitest suite', () => {
  assert.equal(runStep(job(frontend, 'test'), 'Run vitest suite'), 'node --test ../scripts/ci-sharding.test.mjs ../scripts/ci-lanes.test.mjs ../scripts/ci-go-affected.test.mjs && npx vitest run');
});

test('the renderer smoke shards cover every @T0 and @P0 case between them, and typecheck once', () => {
  const block = job(frontend, 'renderer-smoke');
  const shards = block.match(/^        shard: \[(.*)\]$/m)[1].split(', ').map(Number);
  assert.deepEqual(shards, [1, 2]);
  // Without this, one shard's failure would cancel the other's cases.
  assert.match(block, /^      fail-fast: false$/m);
  assert.match(block, /^    timeout-minutes: 45$/m);
  assert.equal(runStep(block, 'Run renderer smoke suite'), `CI=true npm run test:e2e:renderer -- --shard=\${{ matrix.shard }}/${shards.length}`);
  const { scripts } = JSON.parse(readFileSync(new URL('../frontend/package.json', import.meta.url), 'utf8'));
  assert.equal(scripts['test:e2e:renderer'], 'playwright test --grep "@T0|@P0"');
  assert.match(block, /- name: Typecheck e2e suite\n        if: matrix\.shard == 1\n/);
  assert.equal(runStep(block, 'Typecheck e2e suite'), 'npm run typecheck:e2e');
});

test('two lint shards cover every package exactly once, and an empty one fails', t => {
  const block = job(go, 'lint');
  assert.match(block, /shard: \[0, 1\]/);
  const packages = Array.from({ length: 7 }, (_, i) => `/internal/pkg${i}`);
  const inventory = packages.map(pkg => process.cwd() + pkg).join('\n') + '\n';
  const script = shard => runStep(block, "Pick this shard's packages").replaceAll('${{ matrix.shard }}', String(shard));
  const linted = [];
  for (const shard of [0, 1]) {
    const { result, outputs } = execute(t, script(shard), inventory);
    assert.equal(result.status, 0, result.stderr);
    linted.push(...outputs.replace('packages=', '').trim().split(' '));
  }
  assert.deepEqual(linted.sort(), packages.map(pkg => `.${pkg}`));
  assert.notEqual(execute(t, script(0), '').result.status, 0);
});
