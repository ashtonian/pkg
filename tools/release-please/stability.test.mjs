import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { setLogger } from 'release-please';
import {
  apicompatTool, apiProblems, checkStability, envelopeProblems, errorCodeProblems, ERROR_CODES, ledgerProblems,
  releaseReading, RETIRED_CODES, WIRE_ENVELOPES, Worktrees,
} from './stability.mjs';

setLogger({ error() {}, warn() {}, info() {}, debug() {}, trace() {} });

const CONFIG = {
  'release-type': 'go',
  'include-component-in-tag': true,
  'include-v-in-tag': true,
  'tag-separator': '/',
  'bump-minor-pre-major': true,
  plugins: ['first-parent', 'go-work-sum'],
  packages: { a: {}, b: {}, quarry: {} },
};
const FILES = { configFile: 'release-please-config.json', manifestFile: '.release-please-manifest.json' };

// fixture is a repository on main with release paths a, b and quarry,
// released at 0.1.0 (tagged <path>/v0.1.0), and a feature branch to commit on.
function fixture(t, files = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'stability-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_SYSTEM: '/dev/null' };
  const git = (...args) => execFileSync('git', ['-C', dir, '-c', 'user.name=t', '-c', 'user.email=t@example.com', ...args], { encoding: 'utf8', env }).trim();
  const write = (name, content) => {
    fs.mkdirSync(path.dirname(path.join(dir, name)), { recursive: true });
    fs.writeFileSync(path.join(dir, name), content);
  };
  const remove = name => fs.rmSync(path.join(dir, name));
  const commit = (message, changes = {}) => {
    for (const [name, content] of Object.entries(changes)) {
      if (content === null) remove(name);
      else write(name, content);
    }
    git('add', '-A');
    git('commit', '-q', '--allow-empty', '-m', message);
    return git('rev-parse', 'HEAD');
  };
  git('init', '-q', '-b', 'main');
  commit('chore: release main', {
    'release-please-config.json': `${JSON.stringify(CONFIG, null, 2)}\n`,
    '.release-please-manifest.json': `${JSON.stringify({ a: '0.1.0', b: '0.1.0', quarry: '0.1.0' })}\n`,
    'a/a.txt': 'a\n',
    'b/b.txt': 'b\n',
    ...files,
  });
  for (const releasePath of ['a', 'b', 'quarry']) git('tag', `${releasePath}/v0.1.0`);
  git('switch', '-q', '-c', 'feature');
  return { dir, git, commit };
}

const read = (repo, pullRequest) => releaseReading(repo.dir, { base: 'main', head: 'feature', number: 7, body: '', ...pullRequest }, FILES);

test('a branch commit breaks only the paths it touches, under a subject that does not break', async t => {
  const repo = fixture(t);
  repo.commit('feat(a)!: replace a', { 'a/a.txt': 'a2\n' });
  repo.commit('fix(b): mend b', { 'b/b.txt': 'b2\n' });

  const reading = await read(repo, { title: 'feat: replace a, mend b' });

  assert.deepEqual(Object.fromEntries(reading), { a: { breaking: true, changed: true }, b: { breaking: false, changed: true } });
});

test('a breaking subject breaks every path when no branch commit breaks', async t => {
  const repo = fixture(t);
  repo.commit('feat(a): extend a', { 'a/a.txt': 'a2\n' });
  repo.commit('fix(b): mend b', { 'b/b.txt': 'b2\n' });

  const reading = await read(repo, { title: 'feat!: extend a, mend b' });

  assert.equal(reading.get('a').breaking, true);
  assert.equal(reading.get('b').breaking, true);
});

test('a breaking subject over a breaking branch commit breaks only that commit\'s paths', async t => {
  const repo = fixture(t);
  repo.commit('feat(a)!: replace a', { 'a/a.txt': 'a2\n' });
  repo.commit('fix(b): mend b', { 'b/b.txt': 'b2\n' });

  const reading = await read(repo, { title: 'feat!: replace a, mend b' });

  assert.equal(reading.get('a').breaking, true);
  assert.equal(reading.get('b').breaking, false);
});

test('the commit override stands in for every commit of the pull request', async t => {
  const repo = fixture(t);
  repo.commit('feat(a)!: replace a', { 'a/a.txt': 'a2\n', 'b/b.txt': 'b2\n' });
  const override = message => `Notes.\n\nBEGIN_COMMIT_OVERRIDE\n${message}\nEND_COMMIT_OVERRIDE\n`;

  const fixed = await read(repo, { title: 'feat!: replace a', body: override('fix: mend a and b') });
  const broken = await read(repo, { title: 'fix: mend a and b', body: override('fix!: replace a and b\n\nBREAKING CHANGE: a is a2.') });

  assert.deepEqual([fixed.get('a').breaking, fixed.get('b').breaking], [false, false]);
  assert.deepEqual([broken.get('a').breaking, broken.get('b').breaking], [true, true]);
});

test('a breaking commit the branch reverted breaks nothing, and changes nothing', async t => {
  const repo = fixture(t);
  const replaced = repo.commit('feat(a)!: replace a', { 'a/a.txt': 'a2\n' });
  repo.git('revert', '--no-edit', replaced);
  repo.commit('fix(b): mend b', { 'b/b.txt': 'b2\n' });

  const reading = await read(repo, { title: 'fix: mend b' });

  assert.equal(reading.get('a')?.breaking ?? false, false);
  assert.equal(reading.get('a')?.changed ?? false, false);
  assert.deepEqual(reading.get('b'), { breaking: false, changed: true });
});

// fakeCompare answers apicompat's report for a module by the commits its two
// directories are checked out at, recording each comparison.
function fakeCompare(worktrees, reports) {
  const commitOf = dir => [...worktrees.dirs].find(([, root]) => dir.startsWith(`${root}${path.sep}`))[0];
  const calls = [];
  const compare = (oldDir, newDir) => {
    const key = `${commitOf(oldDir)}..${commitOf(newDir)}`;
    calls.push(key);
    const incompatible = reports[key] ?? [];
    return { old: { module: 'example.com/a' }, new: { module: 'example.com/a' }, incompatible, compatible: [] };
  };
  return { compare, calls };
}

function goModules() {
  return { 'a/go.mod': 'module example.com/a\n\ngo 1.27.0\n', 'b/go.mod': 'module example.com/b\n\ngo 1.27.0\n' };
}

test('an incompatible change against the release fails unless release-please releases it as breaking', async t => {
  const repo = fixture(t, goModules());
  const release = repo.git('rev-parse', 'a/v0.1.0');
  const head = repo.commit('fix(a): drop A', { 'a/a.txt': 'a2\n' });
  const worktrees = new Worktrees(repo.dir, fs.mkdtempSync(path.join(os.tmpdir(), 'stability-wt-')));
  t.after(() => worktrees.close());
  const { compare, calls } = fakeCompare(worktrees, { [`${release}..${head}`]: ['A: removed'] });
  const pullRequest = { base: 'main', head, title: 'fix(a): drop A', number: 7, body: '' };

  const plain = await apiProblems(repo.dir, pullRequest, await releaseReading(repo.dir, pullRequest, FILES), { compare, worktrees });
  const marked = { ...pullRequest, title: 'fix(a)!: drop A' };
  const breaking = await apiProblems(repo.dir, marked, await releaseReading(repo.dir, marked, FILES), { compare, worktrees });

  assert.deepEqual(plain.problems, [{ path: 'a', tag: 'a/v0.1.0', breaks: ['A: removed'] }]);
  assert.deepEqual(breaking.problems, []);
  assert.match(breaking.notes.join('\n'), /^a: 1 incompatible API change against a\/v0\.1\.0, which release-please releases as breaking$/m);
  // b is unchanged, so it is never compared.
  assert.deepEqual(new Set(calls), new Set([`${release}..${head}`]));
});

test('taking back what no release shipped, or what main broke before, is not the pull request\'s break', async t => {
  const repo = fixture(t, goModules());
  const release = repo.git('rev-parse', 'a/v0.1.0');
  repo.git('switch', '-q', 'main');
  const base = repo.commit('feat(a)!: replace B, add Extra', { 'a/a.txt': 'a1\n' });
  repo.git('switch', '-q', '-C', 'feature');
  const head = repo.commit('fix(a): drop Extra', { 'a/a.txt': 'a2\n' });
  const worktrees = new Worktrees(repo.dir, fs.mkdtempSync(path.join(os.tmpdir(), 'stability-wt-')));
  t.after(() => worktrees.close());
  const { compare } = fakeCompare(worktrees, {
    [`${release}..${head}`]: ['B: removed'],
    [`${base}..${head}`]: ['Extra: removed'],
  });
  const pullRequest = { base: 'main', head, title: 'fix(a): drop Extra', number: 7, body: '' };

  const { problems } = await apiProblems(repo.dir, pullRequest, await releaseReading(repo.dir, pullRequest, FILES), { compare, worktrees });

  assert.deepEqual(problems, []);
});

test('a module with no release, or no Go module at its release, has no API to hold to', async t => {
  const repo = fixture(t);
  repo.git('tag', '-d', 'b/v0.1.0');
  const head = repo.commit('feat: make a and b Go modules', goModules());
  const worktrees = new Worktrees(repo.dir, fs.mkdtempSync(path.join(os.tmpdir(), 'stability-wt-')));
  t.after(() => worktrees.close());
  const compare = () => assert.fail('nothing to compare');
  const pullRequest = { base: 'main', head, title: 'feat: make a and b Go modules', number: 7, body: '' };

  const { problems, notes } = await apiProblems(repo.dir, pullRequest, await releaseReading(repo.dir, pullRequest, FILES), { compare, worktrees });

  assert.deepEqual(problems, []);
  assert.deepEqual(notes.sort(), ['a is no Go module at a/v0.1.0, so its API has none to hold to', 'b has no release yet, so its API has none to hold to']);
});

const codes = (...list) => list.map(([code, status]) => ({ code, status, message: `${code} text` }));

test('a released error code stays with its status, in the catalog or retired, and a retired one stays retired', () => {
  const released = { catalog: codes(['E1', 422], ['E2', 500], ['E3', 400]), retired: codes(['E9', 500]) };

  assert.deepEqual(errorCodeProblems(released, { catalog: codes(['E1', 422], ['E3', 400], ['E4', 422]), retired: codes(['E2', 500], ['E9', 500]) }, 'quarry/v1.0.0'), []);
  assert.deepEqual(errorCodeProblems(released, { catalog: codes(['E1', 409], ['E9', 500]), retired: codes(['E3', 422]) }, 'quarry/v1.0.0'), [
    'E1 answered 422 in quarry/v1.0.0 and answers 409 now: a code keeps its status, so the new answer takes a new code',
    `E2 (500) is in quarry/v1.0.0's error catalog and is gone: keep it, or retire it in ${RETIRED_CODES} with its status`,
    'E3 answered 400 in quarry/v1.0.0 and answers 422 now: a code keeps its status, so the new answer takes a new code',
    'E9 is retired in quarry/v1.0.0 and is in the catalog again: a retired code is never reused',
  ]);
  assert.deepEqual(errorCodeProblems(released, { catalog: codes(['E1', 422], ['E2', 500], ['E3', 400]), retired: [] }, 'quarry/v1.0.0'), [
    `E9 is retired in quarry/v1.0.0 and is no longer in ${RETIRED_CODES}: a retired code is never reused`,
  ]);
});

test('a released envelope member stays, with its JSON types; a new one is free', () => {
  const released = { page: { '$.items': ['array'], '$.page_info.total_count': ['number'] }, error: { '$.code': ['string'] } };

  assert.deepEqual(envelopeProblems(released, { page: { '$.items': ['array'], '$.page_info.total_count': ['number'], '$.next': ['string'] }, error: { '$.code': ['string'] } }, 'quarry/v1.0.0'), []);
  assert.deepEqual(envelopeProblems(released, { page: { '$.items': ['array', 'null'] } }, 'quarry/v1.0.0'), [
    "the page envelope's $.items was array in quarry/v1.0.0 and is array|null now: a released member keeps its JSON types",
    "the page envelope's $.page_info.total_count is in quarry/v1.0.0 and is gone: a released member stays",
    "the error envelope's $.code is in quarry/v1.0.0 and is gone: a released member stays",
  ]);
});

test('the ledgers are held to quarry\'s latest release, and a release without one holds nothing', async t => {
  const repo = fixture(t, {
    [ERROR_CODES]: JSON.stringify(codes(['E1', 422], ['E2', 500])),
    [RETIRED_CODES]: '[]',
  });
  repo.git('switch', '-q', 'main');
  repo.commit('chore: release main', { [WIRE_ENVELOPES]: JSON.stringify({ page: { '$.items': ['array'] } }) });
  repo.git('tag', 'quarry/v0.2.0');
  repo.git('switch', '-q', '-C', 'feature');
  const head = repo.commit('fix(quarry): retire E2, drop items', {
    [ERROR_CODES]: JSON.stringify(codes(['E1', 422])),
    [RETIRED_CODES]: JSON.stringify(codes(['E2', 500])),
    [WIRE_ENVELOPES]: JSON.stringify({ page: {} }),
  });

  const { problems, notes } = await ledgerProblems(repo.dir, { base: 'main', head });

  assert.deepEqual(problems, ["the page envelope's $.items is in quarry/v0.2.0 and is gone: a released member stays"]);
  assert.deepEqual(notes, []);
  repo.git('tag', '-d', 'quarry/v0.2.0');
  const older = await ledgerProblems(repo.dir, { base: 'main', head });
  assert.deepEqual(older, { problems: [], notes: [`quarry/v0.1.0 has no ${WIRE_ENVELOPES}, so the wire envelopes have none to hold to`] });
});

const hasGo = spawnSync('go', ['version'], { stdio: 'ignore' }).status === 0;

test('apicompat holds a released module\'s API through the whole check', { skip: !hasGo && 'needs the go command' }, async t => {
  const goFiles = body => ({ 'go.work': 'go 1.27.0\n\nuse ./a\n', 'a/go.mod': 'module example.com/a\n\ngo 1.27.0\n', 'a/a.go': `package a\n\n${body}` });
  const repo = fixture(t, goFiles('func A() {}\n\nfunc B() {}\n'));
  const head = repo.commit('fix(a): drop B', goFiles('func A() {}\n'));
  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'stability-wt-'));
  const worktrees = new Worktrees(repo.dir, scratch);
  t.after(() => {
    worktrees.close();
    fs.rmSync(scratch, { recursive: true, force: true });
  });
  const options = { ...FILES, compare: apicompatTool(scratch), worktrees };
  const pullRequest = { base: 'main', head, title: 'fix(a): drop B', number: 7, body: '' };

  const plain = await checkStability(repo.dir, pullRequest, options);
  const marked = await checkStability(repo.dir, { ...pullRequest, title: 'fix(a)!: drop B' }, options);

  assert.deepEqual(plain.api, [{ path: 'a', tag: 'a/v0.1.0', breaks: ['B: removed'] }]);
  assert.deepEqual(marked.api, []);
});
