import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { goModSum } from './gomod.mjs';
import { checkReleaseCommit, checkReleasePullRequest, corrections, releasesBetween, requiredSums } from './release-sums.mjs';

const CLI = fileURLToPath(new URL('check-release-sums.mjs', import.meta.url));
const TITLE = 'chore: release main';
const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_SYSTEM: '/dev/null', GITHUB_ACTIONS: '' };

// A workspace as this repository's: a core module released with a provider
// whose go.mod pins it, on main in a remote, and a clone.
const CORE = 'module example.com/r/core\n\ngo 1.27.0\n';
const provider = version => `module example.com/r/provider\n\ngo 1.27.0\n\nrequire example.com/r/core v${version} // x-release-please-version\n`;
const line = (version, goMod) => `example.com/r/core v${version}/go.mod ${goModSum(goMod)}\n`;
const manifest = version => `${JSON.stringify({ core: version, provider: version })}\n`;

function scratch(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'release-sums-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const gitAt = repo => (...args) => execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.com', ...args], { encoding: 'utf8', env }).trim();
  const work = path.join(dir, 'work');
  fs.mkdirSync(work);
  const git = gitAt(work);
  git('init', '-q', '-b', 'main');
  const commit = (files, message) => {
    for (const [name, content] of Object.entries(files)) {
      fs.mkdirSync(path.dirname(path.join(work, name)), { recursive: true });
      fs.writeFileSync(path.join(work, name), content);
      git('add', name);
    }
    git('commit', '-q', '-m', message);
    return git('rev-parse', 'HEAD');
  };
  const base = commit({
    'go.work': 'go 1.27.0\n\nuse (\n\t./core\n\t./provider\n)\n',
    'go.work.sum': line('0.1.0', CORE),
    'core/go.mod': CORE,
    'provider/go.mod': provider('0.1.0'),
    '.release-please-manifest.json': manifest('0.1.0'),
    'release-please-config.json': '{"separate-pull-requests": false, "packages": {"core": {}, "provider": {}}}\n',
  }, 'feat(core): first');
  const remote = path.join(dir, 'remote.git');
  gitAt(dir)('clone', '-q', '--bare', work, remote);
  git('remote', 'add', 'origin', remote);

  // The release PR release-please builds on main's head: the next version,
  // the provider's pin, and go.work.sum's line for it (sum: its checksum).
  const releasePullRequest = (sum = goModSum(CORE)) => {
    git('switch', '-q', '-c', 'release-please--branches--main');
    const head = commit({
      '.release-please-manifest.json': manifest('0.2.0'),
      'provider/go.mod': provider('0.2.0'),
      'go.work.sum': `${line('0.1.0', CORE)}example.com/r/core v0.2.0/go.mod ${sum}\n`,
    }, TITLE);
    git('switch', '-q', 'main');
    return head;
  };
  // A push to main that changes the core module's go.mod.
  const CHANGED = `${CORE}\nrequire example.com/x v1.0.0\n`;
  const changeCore = () => {
    const sha = commit({ 'core/go.mod': CHANGED }, 'fix(core): require x');
    git('push', '-q', 'origin', 'main');
    return sha;
  };
  const clone = sha => {
    const into = path.join(dir, `clone-${sha.slice(0, 7)}`);
    gitAt(dir)('clone', '-q', remote, into);
    gitAt(into)('fetch', '-q', work, sha);
    gitAt(into)('checkout', '-q', '--detach', sha);
    return into;
  };
  const cli = (repo, ...args) => spawnSync('node', [CLI, '--checkout', repo, ...args], { encoding: 'utf8', env });
  return { git, commit, base, releasePullRequest, changeCore, CHANGED, clone, cli };
}

test('a current release PR holds the go.work.sum line its release requires', async t => {
  const { releasePullRequest, clone, cli } = scratch(t);
  const head = releasePullRequest();
  const repo = clone(head);

  const result = await checkReleasePullRequest(repo, { title: TITLE });
  assert.equal(result.checked, true);
  assert.equal(result.behind, false);
  assert.deepEqual(result.sums, [{ path: 'example.com/r/core', version: 'v0.2.0/go.mod', sum: goModSum(CORE) }]);
  assert.deepEqual([result.add, result.remove], [[], []]);

  const run = cli(repo, '--pull-request');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.match(run.stdout, /^go\.work\.sum at [0-9a-f]{40} holds the 1 go\.mod checksum its release of 2 modules requires; the release PR contains origin\/main at [0-9a-f]{40}\n$/);
});

test('a release PR behind main fails until release-please rebuilds it', async t => {
  const { releasePullRequest, changeCore, clone, cli } = scratch(t);
  const head = releasePullRequest();
  const repo = clone(head);
  const pushed = changeCore();

  const result = await checkReleasePullRequest(repo, { title: TITLE });
  assert.deepEqual([result.checked, result.behind, result.target], [true, true, pushed]);

  const run = cli(repo, '--pull-request');
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, `error: release PR is behind main: wait for release-please to rebuild it (${head} does not contain origin/main at ${pushed})\n`);
});

test("a release PR whose go.work.sum line is not its go.mod's checksum fails with the line to hold", async t => {
  const { releasePullRequest, clone } = scratch(t);
  const repo = clone(releasePullRequest('h1:wrong='));

  const result = await checkReleasePullRequest(repo, { title: TITLE });
  assert.equal(result.behind, false);
  assert.deepEqual(result.add, [line('0.2.0', CORE).trim()]);
  assert.deepEqual(result.remove, ['example.com/r/core v0.2.0/go.mod h1:wrong=']);
});

test('a commit that is not a release PR head has nothing to check', async t => {
  const { git, commit, releasePullRequest, clone, cli } = scratch(t);
  const feature = commit({ 'core/x.go': 'package core\n' }, 'feat(core): x');
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest());
  const release = git('rev-parse', 'HEAD');
  git('switch', '-q', '-c', 'topic');
  commit({ 'core/y.go': 'package core\n' }, 'feat(core): y');
  git('switch', '-q', 'main');
  git('merge', '-q', '--no-ff', '-m', TITLE, 'topic');
  const titled = git('rev-parse', 'HEAD');
  // A feature commit; a release commit, which merges the release PR; and a
  // merge whose message is the release title.
  for (const sha of [feature, release, titled]) {
    const repo = clone(sha);
    assert.deepEqual(await checkReleasePullRequest(repo, { title: TITLE }), { checked: false, head: sha });
    const run = cli(repo, '--pull-request');
    assert.equal(run.status, 0, run.stdout + run.stderr);
    assert.equal(run.stdout, `go.work.sum: ${sha} is not a release PR head; nothing to check\n`);
  }
});

test("a release commit merged behind main fails with the lines its tags' go.mod files require", async t => {
  const { git, releasePullRequest, changeCore, CHANGED, cli } = scratch(t);
  const head = releasePullRequest();
  changeCore();
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, head);
  const merge = git('rev-parse', 'HEAD');

  const result = await checkReleaseCommit(git('rev-parse', '--show-toplevel'), merge);
  assert.deepEqual(result.add, [line('0.2.0', CHANGED).trim()]);
  assert.deepEqual(result.remove, [line('0.2.0', CORE).trim()]);

  const run = cli(git('rev-parse', '--show-toplevel'), '--release-commit', merge);
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, [
    `error: go.work.sum at ${merge} does not hold the go.mod checksums its release requires. Commit the change to main's go.work.sum; the tags stand:`,
    `- ${line('0.2.0', CORE).trim()}`,
    `+ ${line('0.2.0', CHANGED).trim()}`,
    '',
  ].join('\n'));

  const annotated = spawnSync('node', [CLI, '--checkout', git('rev-parse', '--show-toplevel'), '--release-commit', merge], { encoding: 'utf8', env: { ...env, GITHUB_ACTIONS: 'true' } });
  assert.match(annotated.stdout, /^::error title=go\.work\.sum::go\.work\.sum at [0-9a-f]{40} does not hold .*%0A- .*%0A\+ .*\n$/);
});

test('a release commit merged from a current release PR holds its lines', async t => {
  const { git, releasePullRequest, cli } = scratch(t);
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest());
  const run = cli(git('rev-parse', '--show-toplevel'), '--release-commit', git('rev-parse', 'HEAD'));
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.match(run.stdout, /holds the 1 go\.mod checksum its release of 2 modules requires\n$/);
});

// The lines a workspace requires of a release of example.com/w/a at 0.2.0,
// through its replacements, as the go command loads them.
const A = 'module example.com/w/a\n';
const requiring = (module, requires, replaces = '') => `module example.com/w/${module}\n\nrequire ${requires}\n${replaces}`;
const sumsOf = (files, releases = [{ path: 'a', version: '0.2.0' }]) =>
  requiredSums(async file => files[file], releases).then(sums => sums.map(({ path, version }) => `${path} ${version}`));

test("a version replaced with a directory needs no line; one replaced with a released module version needs that module's", async () => {
  const work = (uses, replaces = '') => `go 1.27.0\n\nuse (\n${uses.map(dir => `\t${dir}\n`).join('')})\n${replaces}`;
  const base = { 'a/go.mod': A };
  const cases = [
    ['no replacement', { 'go.work': work(['./a', './b']), 'b/go.mod': requiring('b', 'example.com/w/a v0.2.0') }, ['example.com/w/a v0.2.0/go.mod']],
    ["a workspace module's directory", { 'go.work': work(['./a', './b']), 'b/go.mod': requiring('b', 'example.com/w/a v0.2.0', 'replace example.com/w/a => ../a\n') }, []],
    ["another module's directory, for every workspace module", {
      'go.work': work(['./a', './b', './c']),
      'b/go.mod': requiring('b', 'example.com/w/a v0.2.0'),
      'c/go.mod': requiring('c', 'example.com/z v1.0.0', 'replace example.com/w/a v0.2.0 => ../a\n'),
    }, []],
    ["a directory for another version", { 'go.work': work(['./a', './b']), 'b/go.mod': requiring('b', 'example.com/w/a v0.2.0', 'replace example.com/w/a v0.1.0 => ../a\n') }, ['example.com/w/a v0.2.0/go.mod']],
    ["go.work's directory, over a module's module version", {
      'go.work': work(['./a', './b'], 'replace example.com/w/a => ./a\n'),
      'b/go.mod': requiring('b', 'example.com/w/a v0.2.0', 'replace example.com/w/a => example.com/w/a v0.2.0\n'),
    }, []],
    ['the released module version a fork is replaced with', {
      'go.work': work(['./a', './b']),
      'b/go.mod': requiring('b', 'example.com/fork v1.0.0', 'replace example.com/fork v1.0.0 => example.com/w/a v0.2.0\n'),
    }, ['example.com/w/a v0.2.0/go.mod']],
    ['a released version replaced with another', {
      'go.work': work(['./a', './b'], 'replace example.com/w/a v0.2.0 => example.com/w/a v0.1.0\n'),
      'b/go.mod': requiring('b', 'example.com/w/a v0.2.0'),
    }, []],
    ['a replacement for the version before one for every version', {
      'go.work': work(['./a', './b']),
      'b/go.mod': requiring('b', 'example.com/fork v1.0.0', 'replace example.com/fork => ../fork\nreplace example.com/fork v1.0.0 => example.com/w/a v0.2.0\n'),
    }, ['example.com/w/a v0.2.0/go.mod']],
    ["modules replacing differently what go.work replaces", {
      'go.work': work(['./a', './b', './c'], 'replace example.com/w/a => ./a\n'),
      'b/go.mod': requiring('b', 'example.com/w/a v0.2.0', 'replace example.com/w/a => ../a\n'),
      'c/go.mod': requiring('c', 'example.com/w/a v0.2.0', 'replace example.com/w/a => example.com/w/a v0.1.0\n'),
    }, []],
    ['one directory two modules name differently', {
      'go.work': work(['./a', './b', './c/d']),
      'b/go.mod': requiring('b', 'example.com/w/a v0.2.0', 'replace example.com/w/a => ../a\n'),
      'c/d/go.mod': requiring('d', 'example.com/w/a v0.2.0', 'replace example.com/w/a => ../../a\n'),
    }, []],
  ];
  for (const [name, files, want] of cases) assert.deepEqual(await sumsOf({ ...base, ...files }), want, name);
});

test('a workspace the go command cannot load throws', async () => {
  const b = requiring('b', 'example.com/w/a v0.2.0');
  const refused = [
    [{ 'go.work': 'use ./a\nuse ./missing\n' }, /go\.work: use \.\/missing has no go\.mod/],
    [{ 'go.work': 'use ../outside\n' }, /go\.work: use \.\.\/outside is outside the repository/],
    [{ 'go.work': 'use /abs\n' }, /go\.work: use \/abs is outside the repository/],
    [{ 'go.work': 'use ./b\n', 'b/go.mod': 'require example.com/w/a v0.2.0\n' }, /b\/go\.mod: no module statement/],
    [{ 'go.work': 'use ./a\nuse ./b\nuse ./c\n', 'b/go.mod': requiring('b', 'example.com/w/a v0.2.0', 'replace example.com/w/a => ../a\n'), 'c/go.mod': requiring('c', 'example.com/w/a v0.2.0', 'replace example.com/w/a => example.com/w/a v0.1.0\n') },
      /conflicting replacements for example\.com\/w\/a: a \(b\/go\.mod\) and example\.com\/w\/a v0\.1\.0 \(c\/go\.mod\); replace it in go\.work/],
  ];
  for (const [files, error] of refused) await assert.rejects(sumsOf({ 'a/go.mod': A, 'b/go.mod': b, ...files }), error, JSON.stringify(files));
});

test('the release is what the manifest changed', () => {
  assert.deepEqual(releasesBetween('{"a": "0.1.0", "b": "1.0.0"}', '{"a": "0.2.0", "b": "1.0.0", "c": "0.1.0"}'),
    [{ path: 'a', version: '0.2.0' }, { path: 'c', version: '0.1.0' }]);
  assert.deepEqual(releasesBetween(undefined, '{"a": "0.1.0"}'), [{ path: 'a', version: '0.1.0' }]);
});

test('corrections name a missing line and every other checksum held for its version', () => {
  const sums = [{ path: 'm', version: 'v1.0.0/go.mod', sum: 'h1:right=' }];
  assert.deepEqual(corrections('m v1.0.0/go.mod h1:right=\n', sums), { add: [], remove: [] });
  assert.deepEqual(corrections(undefined, sums), { add: ['m v1.0.0/go.mod h1:right='], remove: [] });
  assert.deepEqual(corrections('m v1.0.0/go.mod h1:right=\nm v1.0.0/go.mod h1:other=\n', sums),
    { add: [], remove: ['m v1.0.0/go.mod h1:other='] });
});

test('the command takes one of its two checks', () => {
  for (const args of [[], ['--pull-request', '--release-commit', 'HEAD']]) {
    const run = spawnSync('node', [CLI, ...args], { encoding: 'utf8', env });
    assert.equal(run.status, 2);
    assert.match(run.stderr, /give one of --pull-request and --release-commit <sha>/);
  }
});
