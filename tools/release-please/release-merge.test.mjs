import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { BY_HAND, PULL_NUMBER, RELEASE_BRANCH, REPOSITORY, TITLE, pullRequest, scratch } from './release-fixture.mjs';

const MERGE = fileURLToPath(new URL('release-merge.mjs', import.meta.url));

// make release-merge from a clone, with a gh on PATH that records each call
// and exits with status: the fixture's runs plus gh's calls.
function merging(t, { status = 0 } = {}) {
  const fixture = scratch(t);
  const bin = fs.mkdtempSync(path.join(os.tmpdir(), 'release-merge-gh-'));
  t.after(() => fs.rmSync(bin, { recursive: true, force: true }));
  const log = path.join(bin, 'calls.jsonl');
  fs.writeFileSync(path.join(bin, 'gh'), `#!/usr/bin/env node
require('node:fs').appendFileSync(${JSON.stringify(log)}, JSON.stringify(process.argv.slice(2)) + '\\n');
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
  const { git, releasePullRequest, merge, calls } = merging(t);
  const head = releasePullRequest();

  const run = await merge();
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, [
    okLine(head, git('rev-parse', 'main')),
    `merging: gh pr merge ${PULL_NUMBER} -R ${REPOSITORY} --merge --match-head-commit ${head} --subject 'chore: release main (#${PULL_NUMBER})' --body ''`,
    '',
  ].join('\n'));
  assert.deepEqual(calls(), [ghMerge(head)]);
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
      github.pulls = [pullRequest(head), pullRequest(head, PULL_NUMBER + 1)];
      return [`error: 2 open release PRs from ${RELEASE_BRANCH} into main\nnothing merged\n`];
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

  // gh refusing the merge, as it does when the head moved since the check.
  fixture = merging(t, { status: 1 });
  const head = fixture.releasePullRequest();
  run = await fixture.merge();
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.equal(run.stderr, 'release-merge failed: gh pr merge exited 1; the release PR is not merged unless gh says so above\n');
  assert.deepEqual(fixture.calls(), [ghMerge(head)]);
});
