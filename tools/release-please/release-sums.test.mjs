import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { TagName } from 'release-please/build/src/util/tag-name.js';
import { Version } from 'release-please/build/src/version.js';
import { goModSum } from './gomod.mjs';
import { RELEASE_PLEASE_AUTHOR, RELEASE_PLEASE_COMMITTER, checkReleaseCommit, checkReleasePullRequest, corrections, pushedReleaseCommits, releaseTag, releasesBetween, requiredSums } from './release-sums.mjs';

const CLI = fileURLToPath(new URL('check-release-sums.mjs', import.meta.url));
const TITLE = 'chore: release main';
const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_SYSTEM: '/dev/null', GITHUB_ACTIONS: '' };

// A workspace as this repository's: a core module released with a provider
// whose go.mod pins it, on main in a remote, and a clone.
const CORE = 'module example.com/r/core\n\ngo 1.27.0\n';
const provider = version => `module example.com/r/provider\n\ngo 1.27.0\n\nrequire example.com/r/core v${version} // x-release-please-version\n`;
const line = (version, goMod) => `example.com/r/core v${version}/go.mod ${goModSum(goMod)}\n`;
const manifest = version => `${JSON.stringify({ core: version, provider: version })}\n`;

// The git environment that makes a commit as role ('AUTHOR' or 'COMMITTER')
// with identity, 'name <email>'.
const as = (role, identity) => {
  const [, name, email] = /^(.*) <(.*)>$/.exec(identity);
  return { [`GIT_${role}_NAME`]: name, [`GIT_${role}_EMAIL`]: email };
};
// release-please's commits, as GitHub makes them for it.
const RELEASE_PLEASE = { ...as('AUTHOR', RELEASE_PLEASE_AUTHOR), ...as('COMMITTER', RELEASE_PLEASE_COMMITTER) };

function scratch(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'release-sums-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const gitAt = (repo, identity = {}) => (...args) => execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.com', ...args], { encoding: 'utf8', env: { ...env, ...identity } }).trim();
  const work = path.join(dir, 'work');
  fs.mkdirSync(work);
  const git = gitAt(work);
  git('init', '-q', '-b', 'main');
  // Commits files with message, as t unless identity says otherwise.
  const commit = (files, message, identity = {}) => {
    for (const [name, content] of Object.entries(files)) {
      fs.mkdirSync(path.dirname(path.join(work, name)), { recursive: true });
      fs.writeFileSync(path.join(work, name), content);
      git('add', name);
    }
    gitAt(work, identity)('commit', '-q', '-m', message);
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

  // The release PR release-please builds on main's head and pushes: the
  // next version, the provider's pin, and go.work.sum's line for it (sum: its
  // checksum). files replace or add to what it changes.
  const releasePullRequest = ({ sum = goModSum(CORE), files = {} } = {}) => {
    git('switch', '-q', '-C', RELEASE_BRANCH, 'main');
    const head = commit({
      '.release-please-manifest.json': manifest('0.2.0'),
      'provider/go.mod': provider('0.2.0'),
      'go.work.sum': `${line('0.1.0', CORE)}example.com/r/core v0.2.0/go.mod ${sum}\n`,
      ...files,
    }, TITLE, RELEASE_PLEASE);
    git('push', '-q', '--force', 'origin', RELEASE_BRANCH);
    git('switch', '-q', 'main');
    return head;
  };
  // A push to main of files.
  const push = (files, message) => {
    const sha = commit(files, message);
    git('push', '-q', 'origin', 'main');
    return sha;
  };
  // A push to main that changes the core module's go.mod.
  const CHANGED = `${CORE}\nrequire example.com/x v1.0.0\n`;
  const changeCore = () => push({ 'core/go.mod': CHANGED }, 'fix(core): require x');
  let clones = 0;
  const clone = (...flags) => {
    const into = path.join(dir, `clone-${clones++}`);
    gitAt(dir)('clone', '-q', ...flags, `file://${remote}`, into);
    return into;
  };
  const cli = (repo, ...args) => spawnSync('node', [CLI, '--checkout', repo, ...args], { encoding: 'utf8', env });
  return { git, commit, base, releasePullRequest, push, changeCore, CHANGED, clone, cli, remote };
}

// release-please's branch for main's release PR.
const RELEASE_BRANCH = 'release-please--branches--main';
const check = repo => checkReleasePullRequest(repo, { releaseBranch: RELEASE_BRANCH });
const okLine = (head, target) =>
  `go.work.sum: ${RELEASE_BRANCH} at ${head}, merged into origin/main at ${target}, holds the 1 go.mod checksum its release of 2 modules requires; merge it with --match-head-commit ${head}\n`;

test("a current release PR's merge holds the go.work.sum line its release requires", async t => {
  const { git, releasePullRequest, clone, cli } = scratch(t);
  const head = releasePullRequest();
  const repo = clone();

  const result = await check(repo);
  assert.deepEqual([result.base, result.stale], [git('rev-parse', 'main'), false]);
  assert.deepEqual(result.releases, [{ path: 'core', version: '0.2.0' }, { path: 'provider', version: '0.2.0' }]);
  assert.deepEqual(result.sums, [{ path: 'example.com/r/core', version: 'v0.2.0/go.mod', sum: goModSum(CORE), heldIn: undefined }]);
  assert.deepEqual([result.add, result.remove], [[], []]);

  const run = cli(repo, '--pull-request');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, okLine(head, git('rev-parse', 'main')));
});

// release-pr rebuilds the release PR only once the release-please run of
// main's newest push has finished; until then the release PR is built from
// an earlier head, whatever the push changed.
test('a release PR built from an earlier main is refused until release-pr rebuilds it', async t => {
  const { git, releasePullRequest, push, changeCore, CHANGED, clone, cli } = scratch(t);
  const built = git('rev-parse', 'main');
  const head = releasePullRequest();
  // Whatever the push changed: nothing released, a released go.mod, or a
  // line the release PR changes too.
  const pushes = [
    () => push({ 'core/x.go': 'package core\n' }, 'feat(core): x'),
    changeCore,
    () => push({ 'provider/go.mod': provider('0.1.1') }, 'fix(provider): pin core 0.1.1'),
  ];
  for (const pushTo of pushes) {
    const pushed = pushTo();
    assert.deepEqual(await check(clone()), { head, target: pushed, base: built, stale: true });
    const run = cli(clone(), '--pull-request');
    assert.equal(run.status, 1, run.stdout + run.stderr);
    assert.equal(run.stdout, `error: release PR built from ${built}, main is at ${pushed}; wait for release-pr to rebuild it (${RELEASE_BRANCH} at ${head}, merged into origin/main at ${pushed})\n`);
  }

  // Rebuilt on main's head, it is checked: here against core's changed go.mod.
  const rebuilt = releasePullRequest();
  const result = await check(clone());
  assert.deepEqual([result.head, result.base, result.stale], [rebuilt, git('rev-parse', 'main'), false]);
  assert.deepEqual(result.add, [line('0.2.0', CHANGED).trim()]);
  assert.deepEqual(result.remove, [line('0.2.0', CORE).trim()]);
});

test("a release PR whose go.work.sum line is not its go.mod's checksum fails with the line to hold", async t => {
  const { git, releasePullRequest, clone, cli } = scratch(t);
  const head = releasePullRequest({ sum: 'h1:wrong=' });
  const repo = clone();

  const result = await check(repo);
  assert.deepEqual(result.add, [line('0.2.0', CORE).trim()]);
  assert.deepEqual(result.remove, ['example.com/r/core v0.2.0/go.mod h1:wrong=']);
  const run = cli(repo, '--pull-request');
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, [
    `error: release PR's merge does not hold in go.work.sum the go.mod checksums its release requires (${RELEASE_BRANCH} at ${head}, merged into origin/main at ${git('rev-parse', 'main')}). Rebuild the release PR (push to main, or rerun the release-pr workflow) rather than editing it:`,
    '- example.com/r/core v0.2.0/go.mod h1:wrong=',
    `+ ${line('0.2.0', CORE).trim()}`,
    '',
  ].join('\n'));
});

// The go command refuses a second checksum for a version, beside the right
// one too.
test('a release PR whose go.work.sum holds another checksum beside the right one fails', async t => {
  const { releasePullRequest, clone, cli } = scratch(t);
  const right = line('0.2.0', CORE);
  releasePullRequest({ files: { 'go.work.sum': `${line('0.1.0', CORE)}${right}example.com/r/core v0.2.0/go.mod h1:other=\n` } });

  const run = cli(clone(), '--pull-request');
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.match(run.stdout, /rather than editing it:\n- example\.com\/r\/core v0\.2\.0\/go\.mod h1:other=\n$/);
});

// code-suggester writes up to 100 files a commit, each commit on the last,
// all with the release PR's title as their message.
test("a release branch of several commits is release-please's build only as one chain of its one message", async t => {
  const { git, commit, releasePullRequest, changeCore, clone, cli } = scratch(t);
  // Builds the release PR on main, then changes the branch with change and
  // pushes it.
  const rebuild = change => {
    releasePullRequest();
    git('switch', '-q', RELEASE_BRANCH);
    change();
    git('push', '-q', '--force', 'origin', RELEASE_BRANCH);
    const head = git('rev-parse', 'HEAD');
    git('switch', '-q', 'main');
    return head;
  };
  const split = rebuild(() => commit({ 'core/CHANGELOG.md': '# 0.2.0\n' }, TITLE, RELEASE_PLEASE));
  const result = await check(clone());
  assert.deepEqual([result.head, result.base, result.stale, result.add, result.remove], [split, git('rev-parse', 'main'), false, [], []]);

  const cases = [
    // A commit pushed onto the build by hand, with the build's message too.
    ['by hand', () => commit({ 'core/NOTES.md': 'n\n' }, TITLE), head => `${head} authored by t <t@example.com>, where release-please's commits are authored by ${RELEASE_PLEASE_AUTHOR}`],
    // GitHub's committer identity, without release-please's author.
    ['committed as GitHub', () => commit({ 'core/NOTES.md': 'n\n' }, TITLE, as('COMMITTER', RELEASE_PLEASE_COMMITTER)), head => `${head} authored by t <t@example.com>, `],
    // release-please's commit amended: its author kept, its committer not.
    ['amended', () => git('commit', '-q', '--amend', '--no-edit'), head => `${head} committed by t <t@example.com>, where GitHub commits release-please's as ${RELEASE_PLEASE_COMMITTER}`],
    // Another message, by the same identity.
    ['edited', () => commit({ 'core/NOTES.md': 'n\n' }, 'docs: notes', RELEASE_PLEASE), head => `${head}'s message differs from `],
    // main merged into the branch.
    ['merged', () => {
      git('switch', '-q', 'main');
      changeCore();
      git('switch', '-q', RELEASE_BRANCH);
      git('merge', '-q', '--no-ff', '-m', TITLE, 'main');
    }, head => `${head} has 2 parents, where each of its commits has one`],
  ];
  for (const [name, change, want] of cases) {
    const head = rebuild(change);
    const target = git('rev-parse', 'main');
    const refused = await check(clone());
    assert.equal(refused.head, head, name);
    assert.ok(refused.problem?.startsWith(want(head)), `${name}: ${refused.problem}`);
    const run = cli(clone(), '--pull-request');
    assert.equal(run.status, 1, run.stdout + run.stderr);
    assert.equal(run.stdout, `error: release PR is not release-please's build: ${refused.problem} (${RELEASE_BRANCH} at ${head}, merged into origin/main at ${target}). Rebuild it: push to main, or rerun the release-pr workflow\n`, name);
  }

  // A branch with no history in common with main.
  git('switch', '-q', '--orphan', 'unrelated');
  const root = commit({ 'core/go.mod': CORE }, TITLE);
  git('push', '-q', '--force', 'origin', `unrelated:${RELEASE_BRANCH}`);
  git('switch', '-q', 'main');
  assert.equal((await check(clone())).problem, `${root} has no parent, where each of its commits has one`);
});

test('a shallow clone fetches the history the check walks', async t => {
  const { git, releasePullRequest, push, clone, cli } = scratch(t);
  push({ 'core/a.go': 'package core\n' }, 'feat(core): a');
  push({ 'core/b.go': 'package core\n' }, 'feat(core): b');
  const head = releasePullRequest();
  const repo = clone('--depth=1');
  assert.equal(execFileSync('git', ['-C', repo, 'rev-parse', '--is-shallow-repository'], { encoding: 'utf8', env }).trim(), 'true');

  const run = cli(repo, '--pull-request');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, okLine(head, git('rev-parse', 'main')));
});

test('the check fails closed on what it cannot resolve', async t => {
  const { git, commit, clone, cli, remote } = scratch(t);
  const repo = clone();

  let run = cli(repo, '--pull-request');
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, `check-release-sums failed: fetching ${RELEASE_BRANCH} from origin: no such branch\n`);

  // A release branch with nothing main lacks: merged already, or never built.
  const main = git('rev-parse', 'main');
  git('push', '-q', 'origin', `main:refs/heads/${RELEASE_BRANCH}`);
  run = cli(repo, '--pull-request');
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, `error: release PR is not release-please's build: it has no commit ${main} lacks (${RELEASE_BRANCH} at ${main}, merged into origin/main at ${main}). Rebuild it: push to main, or rerun the release-pr workflow\n`);

  // A release branch whose merge changes no version.
  git('switch', '-q', '-C', RELEASE_BRANCH);
  const head = commit({ 'core/x.go': 'package core\n' }, TITLE, RELEASE_PLEASE);
  git('push', '-q', '--force', 'origin', RELEASE_BRANCH);
  git('switch', '-q', 'main');
  run = cli(repo, '--pull-request');
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, `error: release PR releases nothing: the merge changes no version in .release-please-manifest.json (${RELEASE_BRANCH} at ${head}, merged into origin/main at ${main})\n`);

  execFileSync('git', ['-C', repo, 'remote', 'set-url', 'origin', `${remote}.missing`], { env });
  run = cli(repo, '--pull-request');
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^check-release-sums failed: fetching main from origin: fatal: .+ does not appear to be a git repository\n/);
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

test('a release commit whose go.work.sum holds another checksum beside the right one fails with the line to remove', async t => {
  const { git, releasePullRequest, cli } = scratch(t);
  const extra = 'example.com/r/core v0.2.0/go.mod h1:other=';
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest({ files: { 'go.work.sum': `${line('0.1.0', CORE)}${line('0.2.0', CORE)}${extra}\n` } }));
  const merge = git('rev-parse', 'HEAD');
  const run = cli(git('rev-parse', '--show-toplevel'), '--release-commit', merge);
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, `error: go.work.sum at ${merge} does not hold the go.mod checksums its release requires. Commit the change to main's go.work.sum; the tags stand:\n- ${extra}\n`);
});

test('a release commit merged from a current release PR holds its lines', async t => {
  const { git, releasePullRequest, cli } = scratch(t);
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest());
  const run = cli(git('rev-parse', '--show-toplevel'), '--release-commit', git('rev-parse', 'HEAD'));
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.match(run.stdout, /holds the 1 go\.mod checksum its release of 2 modules requires\n$/);
});

// The go command keeps no go.work.sum line for a version a workspace
// module's go.sum holds, and refuses another checksum one holds for it.
test("a version a workspace module's go.sum holds needs no go.work.sum line, and may have none", async t => {
  const { git, releasePullRequest, cli } = scratch(t);
  const repo = git('rev-parse', '--show-toplevel');
  const held = line('0.2.0', CORE);
  const head = releasePullRequest({ files: { 'provider/go.sum': held, 'go.work.sum': line('0.1.0', CORE) } });
  const pr = await check(repo);
  assert.deepEqual({ add: pr.add, remove: pr.remove }, { add: [], remove: [] });
  assert.deepEqual(pr.sums.map(sum => sum.heldIn), ['provider/go.sum']);
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, head);
  let run = cli(repo, '--release-commit', 'HEAD');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.match(run.stdout, /holds the 0 go\.mod checksums its release of 2 modules requires\n$/);

  // go.work.sum holding the line as well: the go command would drop it.
  git('reset', '-q', '--hard', 'HEAD^');
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest({ files: { 'provider/go.sum': held } }));
  run = cli(repo, '--release-commit', 'HEAD');
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.match(run.stdout, new RegExp(`the tags stand:\n- ${held.trim().replace(/[.+/]/g, '\\$&')}\n$`));

  // Another checksum in a workspace go.sum fails every build.
  git('reset', '-q', '--hard', 'HEAD^');
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest({ files: { 'provider/go.sum': 'example.com/r/core v0.2.0/go.mod h1:other=\n' } }));
  run = cli(repo, '--release-commit', 'HEAD');
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, `check-release-sums failed: provider/go.sum: example.com/r/core v0.2.0/go.mod h1:other= is not the checksum of the go.mod the release tags, ${goModSum(CORE)}; the go command refuses it\n`);
});

// The release-sums job's push: a feature branch cut before the release, the
// release PR's merge, then the feature's merge, whose manifest is its first
// parent's and not its branch's.
function releasePush(t) {
  const fixture = scratch(t);
  const { git, base, commit, releasePullRequest } = fixture;
  git('switch', '-q', '-c', 'topic');
  commit({ 'core/x.go': 'package core\n' }, 'feat(core): x');
  git('switch', '-q', 'main');
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest());
  const release = git('rev-parse', 'HEAD');
  git('merge', '-q', '--no-ff', '-m', 'feat(core): x (#2)', 'topic');
  const feature = git('rev-parse', 'HEAD');
  git('push', '-q', 'origin', 'main');
  return { ...fixture, repo: git('rev-parse', '--show-toplevel'), before: base, release, feature };
}

const holds = sha => `go.work.sum at ${sha} holds the 1 go.mod checksum its release of 2 modules requires\n`;

test("a push's release commits are the first-parent commits that changed the manifest", async t => {
  const { repo, before, release, feature, cli } = releasePush(t);
  assert.deepEqual(pushedReleaseCommits(repo, { before, after: feature }), [release]);
  assert.deepEqual(pushedReleaseCommits(repo, { before: release, after: feature }), []);

  // release-please failed: no release SHAs, and the push's release is checked.
  const run = cli(repo, '--pushed', `${before}..${feature}`, '--release-shas', '');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, holds(release));
});

test('the commits release-please tagged are checked beside the push\'s, each once', async t => {
  const { git, commit, repo, before, release, feature, cli } = releasePush(t);
  let run = cli(repo, '--pushed', `${before}..${feature}`, '--release-shas', JSON.stringify([release]));
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, holds(release));

  // A later push, on which release-please tagged the earlier release commit.
  const later = commit({ 'core/y.go': 'package core\n' }, 'feat(core): y');
  run = cli(repo, '--pushed', `${feature}..${later}`, '--release-shas', JSON.stringify([release]));
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, holds(release));

  run = cli(repo, '--pushed', `${feature}..${later}`, '--release-shas', '[]');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, `go.work.sum: the push ${feature}..${later} changed no version in .release-please-manifest.json, and release-please tagged no commit; nothing to check\n`);
  assert.equal(git('rev-parse', 'HEAD'), later);
});

test("a push's release commit merged behind main fails, whatever release-please did", async t => {
  const { git, base, releasePullRequest, changeCore, CHANGED, cli } = scratch(t);
  const head = releasePullRequest();
  changeCore();
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, head);
  const merge = git('rev-parse', 'HEAD');
  for (const shas of ['', JSON.stringify([merge])]) {
    const run = cli(git('rev-parse', '--show-toplevel'), '--pushed', `${base}..${merge}`, '--release-shas', shas);
    assert.equal(run.status, 1, run.stdout + run.stderr);
    assert.equal(run.stdout, [
      `error: go.work.sum at ${merge} does not hold the go.mod checksums its release requires. Commit the change to main's go.work.sum; the tags stand:`,
      `- ${line('0.2.0', CORE).trim()}`,
      `+ ${line('0.2.0', CHANGED).trim()}`,
      '',
    ].join('\n'));
  }
});

test("a push is read from a shallow clone's fetched history, and one the history lacks fails closed", async t => {
  const { clone, before, release, feature, cli } = releasePush(t);
  const repo = clone('--depth=1');
  let run = cli(repo, '--pushed', `${before}..${feature}`, '--release-shas', '');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, holds(release));

  const zero = '0'.repeat(40);
  run = cli(repo, '--pushed', `${zero}..${feature}`, '--release-shas', '');
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, `check-release-sums failed: the push's before commit ${zero} is not in the history; check each release commit with --release-commit\n`);
});

// A branch that merged main after a release: the merge changes the manifest
// to the release's versions, which release-please tagged (tag) on the release
// commit it merges. That commit lacks its go.work.sum line, as 0.20.0's did.
function carriedRelease(t, { tag = true } = {}) {
  const fixture = scratch(t);
  const { git, commit, releasePullRequest } = fixture;
  git('switch', '-q', '-c', 'topic');
  const topic = commit({ 'core/x.go': 'package core\n' }, 'feat(core): x');
  git('switch', '-q', 'main');
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest({ files: { 'go.work.sum': line('0.1.0', CORE) } }));
  const release = git('rev-parse', 'HEAD');
  if (tag) for (const path of ['core', 'provider']) git('tag', `${path}/v0.2.0`, release);
  git('push', '-q', '--tags', 'origin', 'main');
  git('switch', '-q', 'topic');
  git('merge', '-q', '--no-ff', '-m', "Merge branch 'main' into topic", 'main');
  const sync = git('rev-parse', 'HEAD');
  git('push', '-q', 'origin', 'topic');
  return { ...fixture, repo: git('rev-parse', '--show-toplevel'), topic, release, sync };
}

const missing = sha => [
  `error: go.work.sum at ${sha} does not hold the go.mod checksums its release requires. Commit the change to main's go.work.sum; the tags stand:`,
  `+ ${line('0.2.0', CORE).trim()}`,
  '',
].join('\n');

test('a merge that carries in an earlier release releases nothing; the release commit answers for it', async t => {
  const { repo, clone, topic, release, sync, cli } = carriedRelease(t);
  const carries = `go.work.sum: ${sync} releases nothing: the versions its manifest changes are tagged on commits it merges (core/v0.2.0, provider/v0.2.0)\n`;
  assert.deepEqual(pushedReleaseCommits(repo, { before: topic, after: sync }), [sync]);
  let run = cli(repo, '--pushed', `${topic}..${sync}`);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, carries);
  run = cli(repo, '--release-commit', release, '--release-commit', sync);
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, missing(release) + carries);

  // A shallow clone fetches the tags with the history.
  const shallow = clone('--depth=1', '--branch', 'topic');
  run = cli(shallow, '--pushed', `${topic}..${sync}`);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, carries);
});

test('a version whose tag the clone lacks, or names no commit the merge descends from, is checked', async t => {
  const untagged = carriedRelease(t, { tag: false });
  let run = untagged.cli(untagged.repo, '--pushed', `${untagged.topic}..${untagged.sync}`);
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, missing(untagged.sync));

  // Tags on a commit off the merge's history.
  const { git, repo, topic, sync, cli } = carriedRelease(t, { tag: false });
  git('switch', '-q', '-c', 'elsewhere', topic + '^');
  git('commit', '-q', '--allow-empty', '-m', 'chore: elsewhere');
  const other = git('rev-parse', 'HEAD');
  for (const path of ['core', 'provider']) git('tag', `${path}/v0.2.0`, other);
  run = cli(repo, '--pushed', `${topic}..${sync}`);
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, missing(sync));
});

test("a release's tag is the Go module tag release-please gives its path", () => {
  const config = JSON.parse(fs.readFileSync(new URL('../../release-please-config.json', import.meta.url), 'utf8'));
  assert.equal(config['include-component-in-tag'], true);
  for (const [path, pkg] of Object.entries(config.packages)) {
    const tag = new TagName(Version.parse('1.2.3'), pkg.component, config['tag-separator'], config['include-v-in-tag']);
    assert.equal(releaseTag({ path, version: '1.2.3' }), tag.toString(), path);
  }
});

// The release-sums job installs no dependency: the release commit checks run
// from the tool's files with Node.js and git alone, and only the release PR
// check loads release-please.
test('the release commit checks need no installed dependency', async t => {
  const { git, base, releasePullRequest } = scratch(t);
  git('merge', '-q', '--no-ff', '-m', `${TITLE} (#1)`, releasePullRequest());
  const merge = git('rev-parse', 'HEAD');
  const repo = git('rev-parse', '--show-toplevel');
  const tool = fs.mkdtempSync(path.join(os.tmpdir(), 'release-sums-tool-'));
  t.after(() => fs.rmSync(tool, { recursive: true, force: true }));
  const here = path.dirname(CLI);
  for (const file of fs.readdirSync(here)) {
    if (file.endsWith('.mjs') && !file.endsWith('.test.mjs')) fs.copyFileSync(path.join(here, file), path.join(tool, file));
  }
  const copy = (...args) => spawnSync('node', [path.join(tool, 'check-release-sums.mjs'), '--checkout', repo, ...args], { encoding: 'utf8', env });

  let run = copy('--pushed', `${base}..${merge}`, '--release-shas', JSON.stringify([merge]), '--release-commit', merge);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, `go.work.sum at ${merge} holds the 1 go.mod checksum its release of 2 modules requires\n`);
  run = copy('--pull-request');
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^check-release-sums failed: Cannot find package 'release-please'/);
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
  const sums = [{ path: 'm', version: 'v1.0.0/go.mod', sum: 'h1:right=', heldIn: undefined }];
  assert.deepEqual(corrections('m v1.0.0/go.mod h1:right=\n', sums), { add: [], remove: [] });
  assert.deepEqual(corrections(undefined, sums), { add: ['m v1.0.0/go.mod h1:right='], remove: [] });
  assert.deepEqual(corrections('m v1.0.0/go.mod h1:right=\nm v1.0.0/go.mod h1:other=\n', sums),
    { add: [], remove: ['m v1.0.0/go.mod h1:other='] });
  // A workspace go.sum holds it: go.work.sum holds none.
  const held = [{ ...sums[0], heldIn: 'b/go.sum' }];
  assert.deepEqual(corrections(undefined, held), { add: [], remove: [] });
  assert.deepEqual(corrections('m v1.0.0/go.mod h1:right=\n', held), { add: [], remove: ['m v1.0.0/go.mod h1:right='] });
});

test('the command takes the release PR check or release commits, well formed', () => {
  const cases = [
    [[], /give --pull-request, or the release commits to check: --pushed <before>\.\.<after>, --release-shas <json>, --release-commit <sha>/],
    [['--pull-request', '--release-commit', 'HEAD'], /give --pull-request, or the release commits/],
    [['--pull-request', '--pushed', 'a..b'], /give --pull-request, or the release commits/],
    [['--pull-request', '--release-shas', ''], /give --pull-request, or the release commits/],
    [['--pushed', 'a'], /--pushed takes <before>\.\.<after>, not "a"/],
    [['--pushed', 'a..b..c'], /--pushed takes <before>\.\.<after>, not "a\.\.b\.\.c"/],
    [['--pushed', '..b'], /--pushed takes <before>\.\.<after>/],
    [['--pushed', 'a..--output=x'], /--pushed takes <before>\.\.<after>/],
    [['--release-shas', 'nope'], /--release-shas takes a JSON array of commit SHAs, not "nope"/],
    [['--release-shas', '{"a":1}'], /--release-shas takes a JSON array of commit SHAs/],
    [['--release-shas', '["HEAD"]'], /--release-shas takes a JSON array of commit SHAs/],
    [['--release-shas', '[]'], /^check-release-sums failed: --release-shas lists the commits release-please tagged for a push: give it with --pushed <before>\.\.<after>, or check commits with --release-commit\n$/],
    [['--release-shas', '', '--release-commit', 'HEAD'], /--release-shas lists the commits release-please tagged for a push/],
    [['--release-shas', `["${'a'.repeat(40)}"]`], /--release-shas lists the commits release-please tagged for a push/],
  ];
  for (const [args, message] of cases) {
    const run = spawnSync('node', [CLI, ...args], { encoding: 'utf8', env });
    assert.equal(run.status, 2, args.join(' '));
    assert.match(run.stderr, message, args.join(' '));
  }
});
