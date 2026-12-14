import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fakeApi } from './fake-api.mjs';
import { githubApi } from './github-api.mjs';
import { awaitPushedRelease } from './merged-release.mjs';

const REPOSITORY = 'owner/repo';
const LABEL = 'autorelease: pending';
const NUMBER = 7;
const TIMEOUT_MS = 120_000;
const INTERVAL_MS = 1000;

// A checkout whose one commit has subject and the release-please config
// labels names (none: release-please's default label).
function pushed(t, subject, labels) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'merged-release-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const config = labels === undefined ? {} : { label: labels.join(',') };
  fs.writeFileSync(path.join(dir, 'release-please-config.json'), `${JSON.stringify(config)}\n`);
  const git = (...args) => execFileSync('git', ['-C', dir, '-c', 'user.name=owner', '-c', 'user.email=owner@example.com', ...args], { encoding: 'utf8', env: { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null' } }).trim();
  git('init', '-q');
  git('add', '.');
  git('commit', '-q', '-m', subject);
  const sha = git('rev-parse', 'HEAD');
  return { dir, sha };
}

// A pull request as GitHub's pulls API answers it.
const pull = ({ number = NUMBER, base = 'main', labels = [LABEL], merged = false, merge = 'f'.repeat(40) } = {}) => ({
  number,
  state: merged ? 'closed' : 'open',
  base: { ref: base },
  labels: labels.map(name => ({ name })),
  merged,
  merge_commit_sha: merge,
});

// Each case's answers are GitHub's to its reads of the pull request in
// turn, the last repeated: the first is the read of its labels.
test('a pushed commit waits only for the release PR it merged', async t => {
  const other = 'e'.repeat(40);
  const cases = [
    { name: 'a subject naming no pull request', subject: 'feat(core): x', answers: [], want: undefined, reads: 0 },
    { name: 'a pull request without the release label', answers: [sha => pull({ labels: ['bug'], merged: true, merge: sha })], want: undefined, reads: 1 },
    { name: 'a pull request into another branch', answers: [sha => pull({ base: 'next', merged: true, merge: sha })], want: undefined, reads: 1 },
    // release-please splits the config's label at commas and finds a merged
    // release PR by every label.
    { name: 'a pull request without every configured label', labels: [LABEL, 'release'], answers: [sha => pull({ merged: true, merge: sha })], want: undefined, reads: 1 },
    { name: 'a number that names no pull request', answers: [() => 404], want: undefined, reads: 1 },
    { name: 'a release PR GitHub shows merged as another commit', answers: [() => pull(), () => pull({ merged: true, merge: other })], want: undefined, reads: 2 },
    { name: 'a release PR GitHub shows merged as the commit', answers: [() => pull(), sha => pull({ merged: true, merge: sha })], want: NUMBER, reads: 2 },
    // GitHub's own failure passes; the wait reads again.
    { name: 'a release PR GitHub shows merged as the commit after a failed read', answers: [() => pull(), () => 502, sha => pull({ merged: true, merge: sha })], want: NUMBER, reads: 3, waited: INTERVAL_MS },
    // make release-merge takes the labels off a release PR it replaces.
    { name: 'a release PR that loses its labels while it waits', answers: [() => pull(), () => pull(), () => pull({ labels: [] })], want: undefined, reads: 3, waited: INTERVAL_MS },
    {
      name: 'a release PR GitHub shows merged as the commit on the third read',
      labels: [LABEL, 'release'],
      answers: [() => pull({ labels: [LABEL, 'release'] }), () => pull({ labels: [LABEL, 'release'] }), () => pull({ labels: [LABEL, 'release'] }), sha => pull({ labels: [LABEL, 'release'], merged: true, merge: sha })],
      want: NUMBER,
      reads: 4,
      waited: 2 * INTERVAL_MS,
    },
  ];
  for (const tt of cases) {
    await t.test(tt.name, async t => {
      const { dir, sha } = pushed(t, tt.subject ?? `chore: release main (#${NUMBER})`, tt.labels);
      const { apiUrl, requests } = await fakeApi(t, () => {
        const answer = tt.answers[Math.min(requests.length, tt.answers.length) - 1]?.(sha);
        if (answer === undefined) return { status: 500, body: {} };
        if (answer === 404 || answer === 502) return { status: answer, body: {} };
        return { body: answer };
      });
      let clock = 0;
      const now = () => clock;
      const sleep = async ms => {
        clock += ms;
      };

      const got = await awaitPushedRelease(githubApi({ apiUrl }), REPOSITORY, { checkout: dir, branch: 'main', sha, timeoutMs: TIMEOUT_MS, intervalMs: INTERVAL_MS, now, sleep });
      assert.equal(got, tt.want);
      assert.equal(requests.length, tt.reads);
      for (const request of requests) assert.equal(request.url.pathname, `/repos/${REPOSITORY}/pulls/${NUMBER}`);
      assert.equal(clock, tt.waited ?? 0);
    });
  }
});

test('a release PR GitHub does not show merged within the bound fails the wait', async t => {
  const { dir, sha } = pushed(t, `chore: release main (#${NUMBER})`);
  const { apiUrl, requests } = await fakeApi(t, () => ({ body: pull() }));
  let clock = 0;
  const now = () => clock;
  const sleep = async ms => {
    clock += ms;
  };

  await assert.rejects(
    awaitPushedRelease(githubApi({ apiUrl }), REPOSITORY, { checkout: dir, branch: 'main', sha, timeoutMs: 3 * INTERVAL_MS, intervalMs: INTERVAL_MS, now, sleep }),
    { message: `GitHub does not show pull request #${NUMBER} merged after 3 s` },
  );
  // The label read, then one read at 0, 1, 2 and 3 s.
  assert.equal(requests.length, 1 + 4);
  assert.equal(clock, 3 * INTERVAL_MS);
});

test('an answer that is not the pull request fails the wait', async t => {
  const { dir, sha } = pushed(t, `chore: release main (#${NUMBER})`);
  const { apiUrl } = await fakeApi(t, () => ({ body: pull({ number: NUMBER + 1 }) }));

  await assert.rejects(
    awaitPushedRelease(githubApi({ apiUrl }), REPOSITORY, { checkout: dir, branch: 'main', sha, timeoutMs: TIMEOUT_MS }),
    { message: new RegExp(`^GET http://127\\.0\\.0\\.1:\\d+/repos/${REPOSITORY}/pulls/${NUMBER}: the answer is not pull request #${NUMBER} with its labels$`) },
  );
});
