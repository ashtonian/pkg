import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { BY_HAND, PULL_NUMBER, RELEASE_BRANCH, RELEASE_LABEL, REPOSITORY, TITLE, env, pullRequest, scratch } from './release-fixture.mjs';

const MERGE = fileURLToPath(new URL('release-merge.mjs', import.meta.url));
const RELEASE_REF = `refs/heads/${RELEASE_BRANCH}`;
const MERGER = { name: 'merger', email: 'merger@example.com' };

// make release-merge from a clone that makes commits as MERGER (identity
// false: as no one) and signs them with an SSH key of its own (signing
// false: one that names a key it lacks), with a gh on PATH that records
// each call and reopens the release PR as GitHub does. The fixture's runs
// plus the clone, gh's calls, and the moves of another push at either
// point of the merge's push.
function merging(t, { signing = true, identity = true } = {}) {
  const fixture = scratch(t);
  const bin = fs.mkdtempSync(path.join(os.tmpdir(), 'release-merge-gh-'));
  t.after(() => fs.rmSync(bin, { recursive: true, force: true }));
  const log = path.join(bin, 'calls.jsonl');
  fs.writeFileSync(path.join(bin, 'gh'), `#!/usr/bin/env node
const args = process.argv.slice(2);
const fs = require('node:fs');
fs.appendFileSync(${JSON.stringify(log)}, JSON.stringify(args) + '\\n');
if (args[0] === 'pr' && args[1] === 'reopen') fs.rmSync(${JSON.stringify(fixture.closedMarker)}, { force: true });
`, { mode: 0o755 });
  const key = path.join(bin, 'signing-key');
  execFileSync('ssh-keygen', ['-q', '-t', 'ed25519', '-N', '', '-C', 'release-merge test', '-f', key]);
  const checkout = fixture.clone();
  const config = (...args) => execFileSync('git', ['-C', checkout, 'config', ...args], { env });
  // With useConfigOnly git never makes up an identity from the host's name,
  // which one machine's name allows and another's does not.
  config('user.useConfigOnly', 'true');
  if (identity) {
    config('user.name', MERGER.name);
    config('user.email', MERGER.email);
  }
  config('gpg.format', 'ssh');
  config('user.signingkey', signing ? key : path.join(bin, 'no-such-key'));
  const merge = (args = []) => fixture.run(MERGE, ['--checkout', checkout, ...args], { PATH: `${bin}${path.delimiter}${process.env.PATH}` });
  const calls = () => (fs.existsSync(log) ? fs.readFileSync(log, 'utf8').trim().split('\n').map(line => JSON.parse(line)) : []);
  // Runs script on the remote as another push between the check's read
  // and the merge's push would: before the remote advertises its refs to
  // the push, which the push's leases then compare (remote.origin.receivepack
  // runs it ahead of git receive-pack); or after, as the push lands, which
  // the remote's own update of each ref from the commit advertised then
  // refuses (a pre-push hook runs it).
  const anotherPush = (when, script) => {
    if (when === 'after the check') {
      const wrapper = path.join(bin, 'receive-pack');
      fs.writeFileSync(wrapper, `#!/bin/sh\nset -e\n${script}\nexec git receive-pack "$@"\n`, { mode: 0o755 });
      config('remote.origin.receivepack', wrapper);
      return;
    }
    const hook = path.join(checkout, '.git', 'hooks', 'pre-push');
    fs.writeFileSync(hook, `#!/bin/sh\nset -e\n${script}\n`, { mode: 0o755 });
  };
  const remoteRef = ref => fixture.remoteGit('for-each-ref', '--format=%(objectname)', ref);
  return { ...fixture, checkout, merge, calls, anotherPush, remoteRef };
}

const okLine = (head, target) =>
  `go.work.sum: ${RELEASE_BRANCH} at ${head}, merged into origin/main at ${target}, holds the 1 go.mod checksum its release of 2 modules requires; merge it with --match-head-commit ${head}`;
const pushCommand = (checkout, target, head, merge) =>
  `git -C ${checkout} push --atomic --force-with-lease=refs/heads/main:${target} --force-with-lease=${RELEASE_REF}:${head} origin ${merge}:refs/heads/main :${RELEASE_REF}`;

test('a release PR the check passes is merged as a signed merge of its head onto the main the check read, and its branch deleted', async t => {
  const { git, releasePullRequest, merge, calls, checkout, remoteGit, remoteRef } = merging(t);
  const head = releasePullRequest();
  const target = git('rev-parse', 'main');

  const run = await merge();
  assert.equal(run.status, 0, run.stdout + run.stderr);
  const merged = remoteRef('refs/heads/main');
  assert.deepEqual(remoteGit('log', '-1', '--format=%P', merged).split(' '), [target, head]);
  assert.equal(remoteGit('log', '-1', '--format=%T', merged), remoteGit('rev-parse', `${head}^{tree}`));
  assert.equal(remoteGit('log', '-1', '--format=%B', merged), `${TITLE} (#${PULL_NUMBER})`);
  const merger = `${MERGER.name} <${MERGER.email}>`;
  assert.equal(remoteGit('log', '-1', '--format=%an <%ae>|%cn <%ce>', merged), `${merger}|${merger}`);
  assert.match(remoteGit('cat-file', 'commit', merged), /^gpgsig -----BEGIN SSH SIGNATURE-----$/m);
  assert.equal(remoteRef(RELEASE_REF), '');
  assert.equal(run.stdout, [
    okLine(head, target),
    `merging: ${pushCommand(checkout, target, head, merged)}`,
    `merged release PR #${PULL_NUMBER} as ${merged} onto ${target}`,
    '',
  ].join('\n'));
  assert.deepEqual(calls(), []);
});

// Another push between the check's read and the merge's push merges
// nothing: the leases refuse one that lands before the remote advertises
// its refs to the push, the remote one that lands as the push does, and
// either refusal is the whole push's (--atomic). A release PR GitHub closed
// on the refused deletion of its branch (#478, as a push to main during the
// merge's push measured) is reopened.
test('another push to main or to the release branch during the merge merges nothing', async t => {
  const cases = [
    {
      name: 'main moved after the check',
      when: 'after the check',
      move: ({ remote, remoteGit }) => {
        const moved = remoteGit('commit-tree', 'main^{tree}', '-p', 'main', '-m', 'feat(core): concurrent');
        return { ref: 'refs/heads/main', to: moved, script: `git --git-dir ${remote} update-ref refs/heads/main ${moved}` };
      },
    },
    // A main moved back is one the merge would fast-forward: only the lease
    // on main refuses it.
    {
      name: 'main moved back after the check',
      when: 'after the check',
      earlier: ({ push }) => push({ 'NOTES.md': 'notes\n' }, 'docs: notes'),
      move: ({ remote, remoteGit }) => {
        const moved = remoteGit('rev-parse', 'main~1');
        return { ref: 'refs/heads/main', to: moved, script: `git --git-dir ${remote} update-ref refs/heads/main ${moved}` };
      },
    },
    {
      name: 'release PR rebuilt after the check',
      when: 'after the check',
      move: ({ remote, remoteGit }) => {
        const moved = remoteGit('commit-tree', `${RELEASE_BRANCH}^{tree}`, '-p', 'main', '-m', TITLE);
        return { ref: RELEASE_REF, to: moved, script: `git --git-dir ${remote} update-ref ${RELEASE_REF} ${moved}` };
      },
    },
    {
      name: 'main moved during the push',
      when: 'during the push',
      closes: true,
      move: ({ remote, remoteGit }) => {
        const moved = remoteGit('commit-tree', 'main^{tree}', '-p', 'main', '-m', 'feat(core): concurrent');
        return { ref: 'refs/heads/main', to: moved, script: `git --git-dir ${remote} update-ref refs/heads/main ${moved}` };
      },
    },
    {
      name: 'release PR rebuilt during the push',
      when: 'during the push',
      move: ({ remote, remoteGit }) => {
        const moved = remoteGit('commit-tree', `${RELEASE_BRANCH}^{tree}`, '-p', 'main', '-m', TITLE);
        return { ref: RELEASE_REF, to: moved, script: `git --git-dir ${remote} update-ref ${RELEASE_REF} ${moved}` };
      },
    },
  ];
  for (const { name, when, closes, earlier, move } of cases) {
    await t.test(name, async t => {
      const fixture = merging(t);
      earlier?.(fixture);
      const head = fixture.releasePullRequest();
      const target = fixture.git('rev-parse', 'main');
      const moved = move(fixture);
      // GitHub's closing of the release PR on the refused push.
      const script = closes ? `${moved.script}\ntouch ${fixture.closedMarker}` : moved.script;
      fixture.anotherPush(when, script);
      const want = { 'refs/heads/main': target, [RELEASE_REF]: head, [moved.ref]: moved.to };

      const run = await fixture.merge();
      assert.equal(run.status, 1, run.stdout + run.stderr);
      assert.equal(fixture.remoteRef('refs/heads/main'), want['refs/heads/main']);
      assert.equal(fixture.remoteRef(RELEASE_REF), want[RELEASE_REF]);
      const why = moved.ref === RELEASE_REF
        ? `${RELEASE_BRANCH} is at ${moved.to}, not ${head}, the head the check passed`
        : `main is at ${moved.to}, not ${target}, the main the check read`;
      const lines = run.stdout.split('\n');
      assert.equal(lines[0], okLine(head, target));
      assert.match(lines[1], new RegExp(`^merging: ${pushCommand(fixture.checkout, target, head, '[0-9a-f]{40}')}$`));
      assert.deepEqual(lines.slice(2), [
        ...(closes ? [`GitHub closed release PR #${PULL_NUMBER} on the refused push; reopened it`] : []),
        `error: GitHub refused the merge's push: ${why}. Wait for release-pr to rebuild the release PR on main's head, then run it again`,
        `release PR #${PULL_NUMBER} not merged`,
        '',
      ]);
      assert.deepEqual(fixture.calls(), closes ? [['pr', 'reopen', String(PULL_NUMBER), '-R', REPOSITORY]] : []);
      assert.equal(fs.existsSync(fixture.closedMarker), false);
    });
  }
});

// A push the remote refuses with neither ref moved (credentials, a hook)
// merges nothing and says so.
test('a push the remote refuses for another reason merges nothing', async t => {
  const fixture = merging(t);
  const head = fixture.releasePullRequest();
  const target = fixture.git('rev-parse', 'main');
  fs.writeFileSync(path.join(fixture.remote, 'hooks', 'pre-receive'), '#!/bin/sh\necho "pushes refused" >&2\nexit 1\n', { mode: 0o755 });

  const run = await fixture.merge();
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(fixture.remoteRef('refs/heads/main'), target);
  assert.equal(fixture.remoteRef(RELEASE_REF), head);
  assert.match(run.stderr, /pushes refused/);
  assert.ok(run.stdout.endsWith([
    "error: GitHub refused the merge's push: git push exited 1, and both refs are where the check read them. Read git's message above, then run it again",
    `release PR #${PULL_NUMBER} not merged`,
    '',
  ].join('\n')), run.stdout);
  assert.deepEqual(fixture.calls(), []);
});

// GitHub marks a pull request merged by a push seconds after the push.
test('the merge waits for GitHub to show the release PR merged', async t => {
  const fixture = merging(t);
  const head = fixture.releasePullRequest();
  const target = fixture.git('rev-parse', 'main');
  let reads = 0;
  fixture.github.rewrite = (url, answer) => {
    if (url.pathname !== `/repos/${REPOSITORY}/pulls/${PULL_NUMBER}`) return answer;
    reads++;
    return reads <= 2 ? { ...answer, body: { ...answer.body, state: 'open', merged: false, merge_commit_sha: 'f'.repeat(40) } } : answer;
  };

  const run = await fixture.merge();
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(reads, 3);
  assert.ok(run.stdout.endsWith(`merged release PR #${PULL_NUMBER} as ${fixture.remoteRef('refs/heads/main')} onto ${target}\n`), run.stdout);
  assert.deepEqual(fixture.remoteGit('log', '-1', '--format=%P', 'main').split(' '), [target, head]);
});

test('a pushed merge GitHub does not show as the release PR\'s merge fails', async t => {
  const unmerged = (url, answer) => (url.pathname === `/repos/${REPOSITORY}/pulls/${PULL_NUMBER}` ? { ...answer, body: { ...answer.body, state: 'open', merged: false } } : answer);
  const other = 'e'.repeat(40);
  const mergedAsOther = (url, answer) => (url.pathname === `/repos/${REPOSITORY}/pulls/${PULL_NUMBER}` ? { ...answer, body: { ...answer.body, merge_commit_sha: other } } : answer);
  for (const [name, rewrite, why] of [
    ['never shown merged', unmerged, `GitHub does not show pull request #${PULL_NUMBER} merged after 1 s`],
    ['shown merged as another commit', mergedAsOther, `GitHub shows it merged as ${other}`],
  ]) {
    await t.test(name, async t => {
      const fixture = merging(t);
      fixture.releasePullRequest();
      const target = fixture.git('rev-parse', 'main');
      fixture.github.rewrite = rewrite;

      const run = await fixture.merge(['--merged-wait', '1']);
      assert.equal(run.status, 2, run.stdout + run.stderr);
      const merged = fixture.remoteRef('refs/heads/main');
      assert.ok(run.stderr.endsWith(`release-merge failed: pushed release PR #${PULL_NUMBER}'s merge ${merged} onto ${target}, but ${why}. release-please tags it only once GitHub shows it merged as ${merged}: read gh pr view ${PULL_NUMBER} -R ${REPOSITORY} --json state,mergeCommit\n`), run.stderr);
    });
  }
});

test('a merger who cannot make the merge commit merges nothing', async t => {
  const cases = [
    { name: 'no git identity', merger: { identity: false }, made: 'making the merge commit of HEAD onto MAIN as you', fix: 'Set user\\.name and user\\.email \\(git config\\)' },
    { name: 'no key to sign with', merger: { signing: false }, made: 'making the signed merge commit of HEAD onto MAIN', fix: 'Set up commit signing \\(git config user\\.signingkey\\)' },
  ];
  for (const tt of cases) {
    await t.test(tt.name, async t => {
      const { releasePullRequest, merge, calls, git, remoteRef } = merging(t, tt.merger);
      const head = releasePullRequest();
      const target = git('rev-parse', 'main');

      const run = await merge();
      assert.equal(run.status, 2, run.stdout + run.stderr);
      const made = tt.made.replace('HEAD', head).replace('MAIN', target);
      assert.match(run.stderr, new RegExp(`^release-merge failed: ${made}: .+\\. ${tt.fix} and run it again; nothing merged\\n$`, 's'));
      assert.equal(remoteRef('refs/heads/main'), target);
      assert.equal(remoteRef(RELEASE_REF), head);
      assert.deepEqual(calls(), []);
    });
  }
});

test('a dry run prints the merge and runs nothing', async t => {
  const { git, releasePullRequest, merge, calls, checkout, remoteRef } = merging(t);
  const head = releasePullRequest();
  const target = git('rev-parse', 'main');

  const run = await merge(['--dry-run']);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, [
    okLine(head, target),
    `dry run, not merging: git -C ${checkout} commit-tree -S -p ${target} -p ${head} -m 'chore: release main (#${PULL_NUMBER})' '${head}^{tree}', then git -C ${checkout} push --atomic --force-with-lease=refs/heads/main:${target} --force-with-lease=${RELEASE_REF}:${head} origin '<merge>:refs/heads/main' :${RELEASE_REF}`,
    '',
  ].join('\n'));
  assert.equal(remoteRef('refs/heads/main'), target);
  assert.deepEqual(calls(), []);
});

// Each refusal pushes nothing and runs no gh, dry run or not.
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
        const main = fixture.remoteRef('refs/heads/main');
        const run = await fixture.merge(args);
        assert.equal(run.status, 1, run.stdout + run.stderr);
        for (const part of want) assert.ok(run.stdout.includes(part), `${JSON.stringify(part)} in ${run.stdout}`);
        assert.match(run.stdout, /\n(release PR #7 not merged|nothing merged)\n$/);
        assert.equal(fixture.remoteRef('refs/heads/main'), main);
        assert.deepEqual(fixture.calls(), []);
      });
    }
  }
});

test('the merge fails closed on what it cannot read', async t => {
  const fixture = merging(t);
  fixture.releasePullRequest();
  fixture.github.status = 500;
  let run = await fixture.merge();
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^release-merge failed: reading the RELEASE_PLEASE_AUTHOR repository variable: GET http:\/\/127\.0\.0\.1:\d+\/.+: HTTP 500\n$/);
  assert.deepEqual(fixture.calls(), []);
  // The variable as a workflow passes it: the release PR's listing fails.
  run = await fixture.run(MERGE, ['--checkout', fixture.checkout], { RELEASE_PLEASE_AUTHOR: '' });
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, new RegExp(`^release-merge failed: GET http://127\\.0\\.0\\.1:\\d+/repos/${REPOSITORY}/pulls\\?state=open&head=owner%3A${RELEASE_BRANCH}&base=main: HTTP 500\n$`));
  assert.deepEqual(fixture.calls(), []);

  run = await fixture.run(MERGE, ['--checkout', fixture.checkout], { GITHUB_REPOSITORY: '' });
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^release-merge failed: give --repo owner\/name, or set GITHUB_REPOSITORY/);

  run = await fixture.run(MERGE, ['--checkout', fixture.checkout, '--merged-wait', '0']);
  assert.equal(run.status, 2, run.stdout + run.stderr);
  assert.match(run.stderr, /^release-merge failed: --merged-wait must be a whole number of seconds from 1, got "0"\n$/);
});
