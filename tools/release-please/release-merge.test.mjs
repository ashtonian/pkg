import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { BY_HAND, PULL_NUMBER, RELEASE_BRANCH, RELEASE_LABEL, REPOSITORY, TITLE, pullRequest, scratch } from './release-fixture.mjs';

const MERGE = fileURLToPath(new URL('release-merge.mjs', import.meta.url));
const gitAt = dir => (...args) => execFileSync('git', ['--git-dir', dir, ...args], { encoding: 'utf8' }).trim();

// make release-merge from a clone, with a gh on PATH that records each call
// and exits with status, merging as GitHub does when status is 0 or merges is
// true: onto the remote's main as it is then, after a push to main of its own
// when moved. The fixture's runs plus gh's calls.
function merging(t, { status = 0, moved = false, merges = status === 0 } = {}) {
  const fixture = scratch(t);
  const bin = fs.mkdtempSync(path.join(os.tmpdir(), 'release-merge-gh-'));
  t.after(() => fs.rmSync(bin, { recursive: true, force: true }));
  const log = path.join(bin, 'calls.jsonl');
  fs.writeFileSync(path.join(bin, 'gh'), `#!/usr/bin/env node
const { execFileSync } = require('node:child_process');
const args = process.argv.slice(2);
require('node:fs').appendFileSync(${JSON.stringify(log)}, JSON.stringify(args) + '\\n');
if (!${merges}) process.exit(${status});
const git = (...a) => execFileSync('git', ['--git-dir', ${JSON.stringify(fixture.remote)}, '-c', 'user.name=GitHub', '-c', 'user.email=noreply@github.com', ...a], { encoding: 'utf8' }).trim();
if (${moved}) git('update-ref', 'refs/heads/main', git('commit-tree', 'main^{tree}', '-p', 'main', '-m', 'feat(core): concurrent'));
const head = args[args.indexOf('--match-head-commit') + 1];
git('update-ref', 'refs/heads/main', git('commit-tree', head + '^{tree}', '-p', 'main', '-p', head, '-m', args[args.indexOf('--subject') + 1]));
process.exit(${status});
`, { mode: 0o755 });
  const merge = (args = []) => fixture.run(MERGE, ['--checkout', fixture.clone(), ...args], { PATH: `${bin}${path.delimiter}${process.env.PATH}` });
  const calls = () => (fs.existsSync(log) ? fs.readFileSync(log, 'utf8').trim().split('\n').map(line => JSON.parse(line)) : []);
  return { ...fixture, merge, calls };
}

const ghMerge = head => ['pr', 'merge', String(PULL_NUMBER), '-R', REPOSITORY, '--merge', '--match-head-commit', head, '--subject', `${TITLE} (#${PULL_NUMBER})`, '--body', ''];
const okLine = (head, target) =>
  `go.work.sum: ${RELEASE_BRANCH} at ${head}, merged into origin/main at ${target}, holds the 1 go.mod checksum its release of 2 modules requires; merge it with --match-head-commit ${head}`;

test('a release PR the check passes is merged at the head it checked, as a merge commit of its title and number', async t => {
  const { git, releasePullRequest, merge, calls, remote } = merging(t);
  const head = releasePullRequest();

  const target = git('rev-parse', 'main');

  const run = await merge();
  assert.equal(run.status, 0, run.stdout + run.stderr);
  const merged = gitAt(remote)('rev-parse', 'main');
  assert.deepEqual(gitAt(remote)('log', '-1', '--format=%P', merged).split(' '), [target, head]);
  assert.equal(run.stdout, [
    okLine(head, target),
    `merging: gh pr merge ${PULL_NUMBER} -R ${REPOSITORY} --merge --match-head-commit ${head} --subject 'chore: release main (#${PULL_NUMBER})' --body ''`,
    `merged release PR #${PULL_NUMBER} as ${merged} onto ${target}`,
    '',
  ].join('\n'));
  assert.deepEqual(calls(), [ghMerge(head)]);
});

// GitHub's merge takes a precondition on the head alone: a push to main
// between the check and the merge is merged under the release PR.
test('a merge onto a main that moved after the check fails, listing the commits released unlisted', async t => {
  const { git, releasePullRequest, merge, calls, remote } = merging(t, { moved: true });
  const head = releasePullRequest();
  const target = git('rev-parse', 'main');

  const run = await merge();
  assert.equal(run.status, 3, run.stdout + run.stderr);
  const merged = gitAt(remote)('rev-parse', 'main');
  const onto = gitAt(remote)('rev-parse', `${merged}^1`);
  assert.notEqual(onto, target);
  assert.ok(run.stdout.endsWith([
    `error: release PR #${PULL_NUMBER} merged as ${merged} onto ${onto}, not onto ${target}, the main its check read: a push to main landed between the check and the merge, so the release (core/v0.2.0, provider/v0.2.0) holds commits none of its release notes lists:`,
    `  ${onto.slice(0, 7)} feat(core): concurrent`,
    `Add them to those versions' GitHub release notes and CHANGELOG.md sections in a docs pull request (CONTRIBUTING.md, Releases). If one is a feature or a breaking change a version's bump does not cover, retract that version in its module's go.mod (and for quarry, npm deprecate @ashtonian/quarry@<version> "<reason>") and release the next. The release-sums job of the merge's release-please run checks its go.work.sum before CI runs: gh run list -R ${REPOSITORY} -w release-please.yml -c ${merged}`,
    '',
  ].join('\n')), run.stdout);
  assert.deepEqual(calls(), [ghMerge(head)]);
});

// gh can fail after GitHub has merged; GitHub's answer decides.
test('a gh that fails after the merge is read back, and the merge checked', async t => {
  const { git, releasePullRequest, merge, calls, remote } = merging(t, { status: 1, merges: true });
  const head = releasePullRequest();
  const target = git('rev-parse', 'main');

  const run = await merge();
  assert.equal(run.status, 0, run.stdout + run.stderr);
  const merged = gitAt(remote)('rev-parse', 'main');
  assert.ok(run.stdout.endsWith(`warning: gh pr merge exited 1, but GitHub shows release PR #${PULL_NUMBER} merged as ${merged}\nmerged release PR #${PULL_NUMBER} as ${merged} onto ${target}\n`), run.stdout);
  assert.deepEqual(calls(), [ghMerge(head)]);
});

// The read-back trusts only an answer about the merge it asked for, and a
// merge of the head the check passed.
test("the merge's read-back refuses an answer about another commit or another head", async t => {
  let fixture = merging(t);
  fixture.releasePullRequest();
  fixture.github.rewrite = (url, answer) => (/\/commits\/[0-9a-f]{40}$/.test(url.pathname) && answer.body?.parents?.length === 2 ? { ...answer, body: { ...answer.body, sha: 'e'.repeat(40) } } : answer);
  let run = await fixture.merge();
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, new RegExp(`^release-merge failed: reading release PR #${PULL_NUMBER} back: GET http://127\\.0\\.0\\.1:\\d+/repos/${REPOSITORY}/commits/[0-9a-f]{40}: the answer is not that commit\\. The check passed main at [0-9a-f]{40} and head [0-9a-f]{40}; if gh pr view ${PULL_NUMBER} -R ${REPOSITORY} shows it merged, its merge's parents must be those two: gh api repos/${REPOSITORY}/commits/\\$\\(gh pr view ${PULL_NUMBER} -R ${REPOSITORY} --json mergeCommit -q \\.mergeCommit\\.oid\\) -q '\\[\\.parents\\[\\]\\.sha\\]'\n$`));

  fixture = merging(t);
  const head = fixture.releasePullRequest();
  const other = 'e'.repeat(40);
  fixture.github.rewrite = (url, answer) => (/\/commits\/[0-9a-f]{40}$/.test(url.pathname) && answer.body?.parents?.length === 2 ? { ...answer, body: { ...answer.body, parents: [answer.body.parents[0], { sha: other }] } } : answer);
  run = await fixture.merge();
  assert.equal(run.status, 3, run.stdout + run.stderr);
  const merged = gitAt(fixture.remote)('rev-parse', 'main');
  assert.ok(run.stdout.endsWith(`error: GitHub merged release PR #${PULL_NUMBER} as ${merged} with head ${other}, not ${head}, the head its check passed. Treat the release as unchecked before anything else merges: git fetch origin main, then node tools/release-please/check-release-sums.mjs --release-commit ${merged}, and read who made each commit of ${fixture.git('rev-parse', 'main')}..${other} (gh api repos/${REPOSITORY}/commits/<sha> -q '[.author.login, .committer.login, .commit.verification.verified]')\n`), run.stdout);
});

test('a dry run prints the merge and runs nothing', async t => {
  const { git, releasePullRequest, merge, calls } = merging(t);
  const head = releasePullRequest();

  const run = await merge(['--dry-run']);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, [
    okLine(head, git('rev-parse', 'main')),
    `dry run, not merging: gh pr merge ${PULL_NUMBER} -R ${REPOSITORY} --merge --match-head-commit ${head} --subject 'chore: release main (#${PULL_NUMBER})' --body ''`,
    '',
  ].join('\n'));
  assert.deepEqual(calls(), []);
});

// Each refusal runs no gh at all, dry run or not.
test('a release PR the check refuses, or one GitHub shows at another head, is not merged', async t => {
  const cases = [
    ['stale', ({ releasePullRequest, push }) => {
      const head = releasePullRequest();
      const pushed = push({ 'core/x.go': 'package core\n' }, 'feat(core): x');
      return ['error: release PR built from ', `, main is at ${pushed}; wait for release-pr to rebuild it (${RELEASE_BRANCH} at ${head}, `];
    }],
    ['not release-please\'s build', ({ git, commit, releasePullRequest }) => {
      releasePullRequest();
      git('switch', '-q', RELEASE_BRANCH);
      const hand = commit({ 'core/NOTES.md': 'n\n' }, TITLE, BY_HAND);
      git('push', '-q', '--force', 'origin', RELEASE_BRANCH);
      git('switch', '-q', 'main');
      return [`error: release PR is not release-please's build: ${hand} authored by owner, `];
    }],
    ['check failure', ({ releasePullRequest }) => {
      releasePullRequest({ sum: 'h1:wrong=' });
      return ["error: release PR's merge does not hold in go.work.sum the go.mod checksums its release requires", '- example.com/r/core v0.2.0/go.mod h1:wrong='];
    }],
    ['no release PR', ({ github, releasePullRequest }) => {
      releasePullRequest();
      github.pulls = [];
      return [`error: no open release PR from ${RELEASE_BRANCH} into main\nnothing merged\n`];
    }],
    ['two release PRs', ({ github, releasePullRequest }) => {
      const head = releasePullRequest();
      github.pulls = [pullRequest(head), pullRequest(head, { number: PULL_NUMBER + 1 })];
      return [`error: 2 open release PRs from ${RELEASE_BRANCH} into main\nnothing merged\n`];
    }],
    // release-please tags only a merged release PR with its label.
    ['without the release label', ({ github, releasePullRequest }) => {
      const head = releasePullRequest();
      github.pulls = [pullRequest(head, { labels: ['release'] })];
      return [`error: release PR #${PULL_NUMBER} lacks '${RELEASE_LABEL}', which release-please finds a merged release PR by: merged, it would never be tagged. Add it (gh pr edit ${PULL_NUMBER} -R ${REPOSITORY} --add-label '${RELEASE_LABEL}') and run it again\n`];
    }],
    // The labels the config's label names, as release-please splits it.
    ['without a configured label', ({ push, releasePullRequest }) => {
      push({ 'release-please-config.json': `{"label": "${RELEASE_LABEL},release", "separate-pull-requests": false, "packages": {"core": {}, "provider": {}}}\n` }, 'chore: label');
      releasePullRequest();
      return [`error: release PR #${PULL_NUMBER} lacks 'release', which release-please finds a merged release PR by:`];
    }],
    ['another head on GitHub', ({ github, releasePullRequest }) => {
      const head = releasePullRequest();
      const other = 'e'.repeat(40);
      github.pulls = [pullRequest(other)];
      return [`error: release PR #${PULL_NUMBER}'s head on GitHub is ${other}, not ${head}, the head the check read from origin; run it again\n`];
    }],
  ];
  for (const [name, arrange] of cases) {
    for (const args of [[], ['--dry-run']]) {
      await t.test(`${name} ${args.join(' ')}`, async t => {
        const fixture = merging(t);
        const want = arrange(fixture);
        const run = await fixture.merge(args);
        assert.equal(run.status, 1, run.stdout + run.stderr);
        for (const part of want) assert.ok(run.stdout.includes(part), `${JSON.stringify(part)} in ${run.stdout}`);
        assert.match(run.stdout, /\n(release PR #7 not merged|nothing merged)\n$/);
        assert.deepEqual(fixture.calls(), []);
      });
    }
  }
});

test('the merge fails closed on what it cannot read or do', async t => {
  let fixture = merging(t);
  fixture.releasePullRequest();
  fixture.github.status = 500;
  let run = await fixture.merge();
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^release-merge failed: reading the RELEASE_PLEASE_AUTHOR repository variable: GET http:\/\/127\.0\.0\.1:\d+\/.+: HTTP 500\n$/);
  assert.deepEqual(fixture.calls(), []);
  // The variable as a workflow passes it: the release PR's listing fails.
  run = await fixture.run(MERGE, ['--checkout', fixture.clone()], { RELEASE_PLEASE_AUTHOR: '' });
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, new RegExp(`^release-merge failed: GET http://127\\.0\\.0\\.1:\\d+/repos/${REPOSITORY}/pulls\\?state=open&head=owner%3A${RELEASE_BRANCH}&base=main: HTTP 500\n$`));
  assert.deepEqual(fixture.calls(), []);

  run = await fixture.run(MERGE, ['--checkout', fixture.clone()], { GITHUB_REPOSITORY: '' });
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^release-merge failed: give --repo owner\/name, or set GITHUB_REPOSITORY/);

  // gh succeeding without GitHub showing the release PR merged.
  fixture = merging(t, { merges: false });
  let head = fixture.releasePullRequest();
  run = await fixture.merge();
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, `release-merge failed: release PR #${PULL_NUMBER} is not shown merged, though gh pr merge succeeded\n`);
  assert.deepEqual(fixture.calls(), [ghMerge(head)]);

  // gh refusing the merge, as it does when the head moved since the check.
  fixture = merging(t, { status: 1 });
  head = fixture.releasePullRequest();
  run = await fixture.merge();
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, `release-merge failed: gh pr merge exited 1, and GitHub shows release PR #${PULL_NUMBER} unmerged\n`);
  assert.deepEqual(fixture.calls(), [ghMerge(head)]);
});
