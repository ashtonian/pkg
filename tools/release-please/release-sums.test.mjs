import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { TagName } from 'release-please/build/src/util/tag-name.js';
import { Version } from 'release-please/build/src/version.js';
import { goModSum } from './gomod.mjs';
import { APP, BY_HAND, CHECK_CLI as CLI, CORE, GITHUB, NO_ACCOUNT, OWNER, RELEASE_BRANCH, RELEASE_PLEASE, RELEASE_PLEASE_IDENTITY, REPOSITORY, TITLE, byClone, byGitHub, env, line, provider, scratch } from './release-fixture.mjs';
import {
  DEFAULT_RELEASE_PLEASE_AUTHOR, WEB_FLOW, checkReleaseCommit, checkReleasePullRequest, corrections, pushedReleaseCommits, releaseBranchProvenance,
  releaseTag, releasesBetween, requiredSums,
} from './release-sums.mjs';

// Where the check says release-please's account came from.
const NO_VARIABLE = 'the default: GitHub reports no RELEASE_PLEASE_AUTHOR repository variable';
const EMPTY_IN_ENV = 'the default: RELEASE_PLEASE_AUTHOR is empty in the environment';
// The release PR check called directly, its commits' provenance read from
// the fixture's API in memory, the account from where the command, with no
// variable set, takes it.
const check = (fixture, repo, author = DEFAULT_RELEASE_PLEASE_AUTHOR, source = NO_VARIABLE) => checkReleasePullRequest(repo, {
  releaseBranch: RELEASE_BRANCH,
  provenance: commits => releaseBranchProvenance(fixture.api, REPOSITORY, commits, author, source),
});
const okLine = (head, target) =>
  `go.work.sum: ${RELEASE_BRANCH} at ${head}, merged into origin/main at ${target}, holds the 1 go.mod checksum its release of 2 modules requires; merge it with --match-head-commit ${head}\n`;
const notBuild = (problem, head, target) =>
  `error: release PR is not release-please's build: ${problem} (${RELEASE_BRANCH} at ${head}, merged into origin/main at ${target}). Rebuild it: push to main, or rerun the release-pr workflow\n`;

test("a current release PR's merge holds the go.work.sum line its release requires", async t => {
  const fixture = scratch(t);
  const { git, releasePullRequest, clone, prCheck } = fixture;
  const head = releasePullRequest();
  const repo = clone();

  const result = await check(fixture, repo);
  assert.deepEqual([result.base, result.stale], [git('rev-parse', 'main'), false]);
  assert.deepEqual(result.releases, [{ path: 'core', version: '0.2.0' }, { path: 'provider', version: '0.2.0' }]);
  assert.deepEqual(result.sums, [{ path: 'example.com/r/core', version: 'v0.2.0/go.mod', sum: goModSum(CORE), heldIn: undefined }]);
  assert.deepEqual([result.add, result.remove], [[], []]);

  const run = await prCheck(repo);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, okLine(head, git('rev-parse', 'main')));
  // What release-pr runs once it has built the release PR.
  const built = await prCheck(repo, ['--build-only']);
  assert.equal(built.status, 0, built.stdout + built.stderr);
  assert.equal(built.stdout, `release PR: ${RELEASE_BRANCH} at ${head} is release-please's build on ${git('rev-parse', 'main')}\n`);
});

// release-pr rebuilds the release PR only once the release-please run of
// main's newest push has finished; until then the release PR is built from
// an earlier head, whatever the push changed.
test('a release PR built from an earlier main is refused until release-pr rebuilds it', async t => {
  const fixture = scratch(t);
  const { git, releasePullRequest, push, changeCore, CHANGED, clone, prCheck } = fixture;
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
    assert.deepEqual(await check(fixture, clone()), { head, target: pushed, base: built, title: TITLE, stale: true });
    const run = await prCheck(clone());
    assert.equal(run.status, 1, run.stdout + run.stderr);
    assert.equal(run.stdout, `error: release PR built from ${built}, main is at ${pushed}; wait for release-pr to rebuild it (${RELEASE_BRANCH} at ${head}, merged into origin/main at ${pushed})\n`);
    // Still release-please's build: release-pr's own check passes it.
    assert.equal((await prCheck(clone(), ['--build-only'])).status, 0);
  }

  // Rebuilt on main's head, it is checked: here against core's changed go.mod.
  const rebuilt = releasePullRequest();
  const result = await check(fixture, clone());
  assert.deepEqual([result.head, result.base, result.stale], [rebuilt, git('rev-parse', 'main'), false]);
  assert.deepEqual(result.add, [line('0.2.0', CHANGED).trim()]);
  assert.deepEqual(result.remove, [line('0.2.0', CORE).trim()]);
});

test("a release PR whose go.work.sum line is not its go.mod's checksum fails with the line to hold", async t => {
  const fixture = scratch(t);
  const { git, releasePullRequest, clone, prCheck } = fixture;
  const head = releasePullRequest({ sum: 'h1:wrong=' });
  const repo = clone();

  const result = await check(fixture, repo);
  assert.deepEqual(result.add, [line('0.2.0', CORE).trim()]);
  assert.deepEqual(result.remove, ['example.com/r/core v0.2.0/go.mod h1:wrong=']);
  const run = await prCheck(repo);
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
  const { releasePullRequest, clone, prCheck } = scratch(t);
  const right = line('0.2.0', CORE);
  releasePullRequest({ files: { 'go.work.sum': `${line('0.1.0', CORE)}${right}example.com/r/core v0.2.0/go.mod h1:other=\n` } });

  const run = await prCheck(clone());
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.match(run.stdout, /rather than editing it:\n- example\.com\/r\/core v0\.2\.0\/go\.mod h1:other=\n$/);
});

// code-suggester writes up to 100 files a commit, each commit on the last,
// all with the release PR's title as their message, and GitHub makes each
// as release-please's account.
test("a release branch is release-please's build only as one chain of its one message that GitHub made for it", async t => {
  const fixture = scratch(t);
  const { git, commit, releasePullRequest, changeCore, clone, prCheck } = fixture;
  // Builds the release PR on main, then changes the branch with change and
  // pushes it: its head, and the commit the check names, the one change
  // returns or else the head.
  const rebuild = change => {
    releasePullRequest();
    git('switch', '-q', RELEASE_BRANCH);
    const named = change();
    git('push', '-q', '--force', 'origin', RELEASE_BRANCH);
    const head = git('rev-parse', 'HEAD');
    git('switch', '-q', 'main');
    return { head, named: typeof named === 'string' ? named : head };
  };
  const { head: split } = rebuild(() => { commit({ 'core/CHANGELOG.md': '# 0.2.0\n' }, TITLE, RELEASE_PLEASE); });
  const result = await check(fixture, clone());
  assert.deepEqual([result.head, result.base, result.stale, result.add, result.remove], [split, git('rev-parse', 'main'), false, [], []]);

  const cases = [
    // A commit with the build's message, pushed onto it from a clone.
    ['by hand', () => commit({ 'core/NOTES.md': 'n\n' }, TITLE, BY_HAND), head => `${head} authored by owner, where release-please's commits are authored by ${DEFAULT_RELEASE_PLEASE_AUTHOR}`],
    // One pushed from a clone under an email no GitHub account has.
    ['no account', () => commit({ 'core/NOTES.md': 'n\n' }, TITLE, byClone(NO_ACCOUNT, NO_ACCOUNT)), head => `${head} authored by t <t@example.com> (no GitHub account), where `],
    // One pushed from a clone under release-please's author identity: GitHub
    // reports its author as release-please's account, by the email.
    ['claiming release-please', () => commit({ 'core/NOTES.md': 'n\n' }, TITLE, byClone(RELEASE_PLEASE_IDENTITY, OWNER)), head => `${head} committed by owner, where GitHub commits release-please's itself, as ${WEB_FLOW}`],
    // One pushed from a clone under release-please's and GitHub's identities:
    // both accounts read as release-please's build, and only the signature refuses it.
    ['claiming release-please and GitHub', () => commit({ 'core/NOTES.md': 'n\n' }, TITLE, byClone(RELEASE_PLEASE_IDENTITY, GITHUB)), head => `${head}'s signature is not one GitHub verified (unsigned), where GitHub signs release-please's commits`],
    // One edited through GitHub's web interface: GitHub commits and signs it.
    ['edited on GitHub', () => commit({ 'core/NOTES.md': 'n\n' }, TITLE, byGitHub(OWNER)), head => `${head} authored by owner, where `],
    // release-please's commit amended and pushed: its author kept, its committer not.
    ['amended', () => {
      git('commit', '-q', '--amend', '--no-edit');
    }, head => `${head} committed by owner, where GitHub commits release-please's itself, as ${WEB_FLOW}`],
    // A commit by hand beneath one of release-please's: every commit counts.
    ['beneath', () => {
      const hand = commit({ 'core/NOTES.md': 'n\n' }, TITLE, BY_HAND);
      commit({ 'core/MORE.md': 'm\n' }, TITLE, RELEASE_PLEASE);
      return hand;
    }, named => `${named} authored by owner, where `],
    // Another message, made by release-please's account.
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
    const { head, named } = rebuild(change);
    const target = git('rev-parse', 'main');
    const refused = await check(fixture, clone());
    assert.equal(refused.head, head, name);
    assert.ok(refused.problem?.startsWith(want(named)), `${name}: ${refused.problem}`);
    for (const args of [[], ['--build-only']]) {
      const run = await prCheck(clone(), args);
      assert.equal(run.status, 1, run.stdout + run.stderr);
      assert.equal(run.stdout, notBuild(refused.problem, head, target), `${name} ${args}`);
    }
  }

  // A branch with no history in common with main.
  git('switch', '-q', '--orphan', 'unrelated');
  const root = commit({ 'core/go.mod': CORE }, TITLE, RELEASE_PLEASE);
  git('push', '-q', '--force', 'origin', `unrelated:${RELEASE_BRANCH}`);
  git('switch', '-q', 'main');
  assert.equal((await check(fixture, clone())).problem, `${root} has no parent, where each of its commits has one`);
});

// A RELEASE_PLEASE_TOKEN secret makes another account the author, which the
// RELEASE_PLEASE_AUTHOR repository variable names: a workflow passes it in
// the environment, empty when unset; elsewhere the check reads it from the API.
test("the account release-please's commits are authored by is the RELEASE_PLEASE_AUTHOR variable's", async t => {
  const fixture = scratch(t);
  const { git, github, releasePullRequest, clone, prCheck } = fixture;
  const head = releasePullRequest({ view: byGitHub(APP) });
  const target = git('rev-parse', 'main');
  // The refusal names where the account came from: a stray value in a shell
  // overrides the variable.
  const authored = source => `${head} authored by release-app[bot], where release-please's commits are authored by ${DEFAULT_RELEASE_PLEASE_AUTHOR} (${source})`;

  assert.equal((await prCheck(clone())).stdout, notBuild(authored(NO_VARIABLE), head, target));
  assert.equal((await prCheck(clone(), [], { RELEASE_PLEASE_AUTHOR: '' })).stdout, notBuild(authored(EMPTY_IN_ENV), head, target));
  // As the release-pr workflow's step fails on it.
  const annotated = await prCheck(clone(), ['--build-only'], { RELEASE_PLEASE_AUTHOR: '', GITHUB_ACTIONS: 'true' });
  assert.equal(annotated.status, 1, annotated.stdout + annotated.stderr);
  assert.ok(annotated.stdout.startsWith(`::error title=release PR::release PR is not release-please's build: ${authored(EMPTY_IN_ENV)} (`), annotated.stdout);
  assert.equal((await prCheck(clone(), [], { RELEASE_PLEASE_AUTHOR: 'release-app[bot]' })).stdout, okLine(head, target));
  github.variable = 'release-app[bot]';
  assert.equal((await prCheck(clone())).stdout, okLine(head, target));
  // The workflow's value is the variable's, as the workflow read it.
  assert.equal((await prCheck(clone(), [], { RELEASE_PLEASE_AUTHOR: '' })).stdout, notBuild(authored(EMPTY_IN_ENV), head, target));

  // Its commits by github-actions[bot] are then another account's.
  const bot = releasePullRequest();
  const run = await prCheck(clone());
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, notBuild(`${bot} authored by ${DEFAULT_RELEASE_PLEASE_AUTHOR}, where release-please's commits are authored by release-app[bot] (the RELEASE_PLEASE_AUTHOR repository variable)`, bot, target));
  const overridden = await prCheck(clone(), [], { RELEASE_PLEASE_AUTHOR: 'other[bot]' });
  assert.equal(overridden.stdout, notBuild(`${bot} authored by ${DEFAULT_RELEASE_PLEASE_AUTHOR}, where release-please's commits are authored by other[bot] (RELEASE_PLEASE_AUTHOR in the environment)`, bot, target));
});

test("the release PR check fails closed when GitHub's answers cannot be read", async t => {
  const fixture = scratch(t);
  const { github, releasePullRequest, clone, prCheck, api } = fixture;
  const head = releasePullRequest();
  const repo = clone();

  github.status = 500;
  let run = await prCheck(repo, [], { RELEASE_PLEASE_AUTHOR: '' });
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, new RegExp(`^check-release-sums failed: GET http://127\\.0\\.0\\.1:\\d+/repos/${REPOSITORY}/commits/${head}: HTTP 500\\n$`));
  // The variable needs a token that can read it.
  github.status = 401;
  run = await prCheck(repo);
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^check-release-sums failed: reading the RELEASE_PLEASE_AUTHOR repository variable, which needs a token that can \(GITHUB_TOKEN, such as gh auth token's\): GET .+: HTTP 401\n$/);
  run = await prCheck(repo, [], { GITHUB_REPOSITORY: '' });
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /give --repo owner\/name, or set GITHUB_REPOSITORY/);

  // An answer for another commit is no answer.
  const other = { get: async () => ({ sha: 'f'.repeat(40) }) };
  await assert.rejects(releaseBranchProvenance(other, REPOSITORY, [head], DEFAULT_RELEASE_PLEASE_AUTHOR), /the answer is not that commit/);
  github.status = undefined;
  assert.equal(await releaseBranchProvenance(api, REPOSITORY, [head], DEFAULT_RELEASE_PLEASE_AUTHOR), undefined);
});

// release-pr's check is of who built the release PR, on whatever head: the
// release it makes is the merge check's to read.
test('the build check reads nothing of the release', async t => {
  const { git, releasePullRequest, clone, prCheck } = scratch(t);
  const head = releasePullRequest({ files: { 'provider/go.mod': 'module example.com/r/provider\n\nrequire (\n' } });

  const merge = await prCheck(clone());
  assert.equal(merge.status, 2, merge.stdout + merge.stderr);
  assert.match(merge.stderr, /^check-release-sums failed: provider\/go\.mod:/);
  const build = await prCheck(clone(), ['--build-only']);
  assert.equal(build.status, 0, build.stdout + build.stderr);
  assert.equal(build.stdout, `release PR: ${RELEASE_BRANCH} at ${head} is release-please's build on ${git('rev-parse', 'main')}\n`);
});

test('a shallow clone fetches the history the check walks', async t => {
  const { git, releasePullRequest, push, clone, prCheck } = scratch(t);
  push({ 'core/a.go': 'package core\n' }, 'feat(core): a');
  push({ 'core/b.go': 'package core\n' }, 'feat(core): b');
  const head = releasePullRequest();
  const repo = clone('--depth=1');
  assert.equal(execFileSync('git', ['-C', repo, 'rev-parse', '--is-shallow-repository'], { encoding: 'utf8', env }).trim(), 'true');

  const run = await prCheck(repo);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, okLine(head, git('rev-parse', 'main')));
});

test('the check fails closed on what it cannot resolve', async t => {
  const { git, commit, clone, prCheck, cli, remote } = scratch(t);
  const repo = clone();

  let run = await prCheck(repo);
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, `check-release-sums failed: fetching ${RELEASE_BRANCH} from origin: no such branch\n`);
  run = cli(repo, '--build-only');
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, 'check-release-sums failed: give --pull-request, or the release commits to check: --pushed <before>..<after>, --release-shas <json>, --release-commit <sha>\n');
  run = cli(repo, '--build-only', '--release-commit', 'HEAD');
  assert.equal(run.stderr, 'check-release-sums failed: --build-only checks the release PR: give it with --pull-request\n');

  // A release branch with nothing main lacks: merged already, or never built.
  const main = git('rev-parse', 'main');
  git('push', '-q', 'origin', `main:refs/heads/${RELEASE_BRANCH}`);
  run = await prCheck(repo);
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, notBuild(`it has no commit ${main} lacks`, main, main));

  // A release branch whose merge changes no version.
  git('switch', '-q', '-C', RELEASE_BRANCH);
  const head = commit({ 'core/x.go': 'package core\n' }, TITLE, RELEASE_PLEASE);
  git('push', '-q', '--force', 'origin', RELEASE_BRANCH);
  git('switch', '-q', 'main');
  run = await prCheck(repo);
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, `error: release PR releases nothing: the merge changes no version in .release-please-manifest.json (${RELEASE_BRANCH} at ${head}, merged into origin/main at ${main})\n`);

  execFileSync('git', ['-C', repo, 'remote', 'set-url', 'origin', `${remote}.missing`], { env });
  run = await prCheck(repo);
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
  const fixture = scratch(t);
  const { git, releasePullRequest, cli } = fixture;
  const repo = git('rev-parse', '--show-toplevel');
  const held = line('0.2.0', CORE);
  const head = releasePullRequest({ files: { 'provider/go.sum': held, 'go.work.sum': line('0.1.0', CORE) } });
  const pr = await check(fixture, repo);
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
  run = copy('--pull-request', '--repo', REPOSITORY);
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
