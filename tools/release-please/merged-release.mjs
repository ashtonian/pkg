// The merge of a release PR as release-please tags it: it lists the merged
// pull requests that carry its labels, so a release is tagged only once
// GitHub shows its release PR merged. make release-merge merges by pushing
// the merge commit, and GitHub marks a pull request merged by a push a second
// or two after the push lands (1.5 to 2.5 s over 12 pushes, #588), so the run
// the push starts can list merged pull requests before then. These wait for it.
import { execFileSync } from 'node:child_process';
import { DEFAULT_LABELS } from 'release-please/build/src/manifest.js';
import { HttpError } from './github-api.mjs';

// The labels release-please finds a merged release PR by, and so tags it
// only with: the config's label at ref, split as release-please splits it
// (manifest.js, parseConfig), else its default.
export function releaseLabels(checkout, ref) {
  const config = JSON.parse(execFileSync('git', ['-C', checkout, 'show', `${ref}:release-please-config.json`], { encoding: 'utf8' }));
  const labels = typeof config.label === 'string' ? config.label.split(',') : DEFAULT_LABELS;
  return labels;
}

// The pull request a merge commit's subject names, "<title> (#N)", as GitHub
// and make release-merge write it, or undefined.
export function mergedPullRequestNumber(subject) {
  const named = / \(#(\d+)\)$/.exec(subject);
  if (named === null) return undefined;
  const number = Number(named[1]);
  return number;
}

// isReleasePullRequest reports whether pull request number, which GitHub
// (api, github-api.mjs) holds in repository, is a release PR into branch:
// one that carries every one of labels.
export async function isReleasePullRequest(api, repository, { number, branch, labels }) {
  const endpoint = `repos/${repository}/pulls/${number}`;
  const pull = await api.find(endpoint);
  if (pull === undefined) return false;
  const release = pull.base?.ref === branch && carriesLabels(api, endpoint, pull, { number, labels });
  return release;
}

// Whether pull, GitHub's answer at endpoint for pull request number, carries
// every one of labels; it throws for an answer that is not that pull request
// with its labels.
function carriesLabels(api, endpoint, pull, { number, labels }) {
  if (pull?.number !== number || !Array.isArray(pull.labels)) throw new Error(`GET ${api.url(endpoint)}: the answer is not pull request #${number} with its labels`);
  const names = pull.labels.map(label => label?.name);
  const carries = labels.every(label => names.includes(label));
  return carries;
}

// How often a wait for a merge reads the pull request.
export const MERGED_POLL_MS = 1000;

// parseWait is the seconds flag gives, a whole number from 1, in milliseconds.
export function parseWait(flag, seconds) {
  if (!/^[1-9]\d*$/.test(seconds ?? '')) throw new Error(`${flag} must be a whole number of seconds from 1, got ${JSON.stringify(seconds)}`);
  const ms = Number(seconds) * 1000;
  return ms;
}

// parseMergedWait is --merged-wait's seconds in milliseconds: the bound on
// waiting for GitHub to show a pushed merge.
export const parseMergedWait = seconds => parseWait('--merged-wait', seconds);

// A read GitHub may answer on the next try: its own failure, or no answer
// within the request's deadline.
const isTransient = err => (err instanceof HttpError && err.status >= 500) || err?.name === 'TimeoutError';

// watchPullRequest reads pull request number from GitHub (api,
// github-api.mjs) every intervalMs, handing each answer to settled, until
// settled returns something other than undefined, which it returns; it throws
// when GitHub has not shown it merged by then within timeoutMs. A read that
// fails on GitHub's side or times out is read again; any other failure
// throws. now and sleep are the clock it reads and waits on, and settled gets
// now.
export async function watchPullRequest(api, repository, { number, timeoutMs, settled, intervalMs = MERGED_POLL_MS, now = Date.now, sleep = ms => new Promise(resolve => setTimeout(resolve, ms)) }) {
  const endpoint = `repos/${repository}/pulls/${number}`;
  const deadline = now() + timeoutMs;
  for (;;) {
    let pull;
    let failed;
    try {
      pull = await api.get(endpoint);
    } catch (err) {
      if (!isTransient(err)) throw err;
      failed = err;
    }
    if (failed === undefined) {
      if (pull?.number !== number) throw new Error(`GET ${api.url(endpoint)}: the answer is not pull request #${number}`);
      if (pull.merged === true && typeof pull.merge_commit_sha !== 'string') throw new Error(`GET ${api.url(endpoint)}: pull request #${number} is merged with no merge commit`);
      const verdict = settled(pull, now());
      if (verdict !== undefined) return verdict;
    }
    if (now() >= deadline) {
      const lastRead = failed === undefined ? '' : `; the last read failed: ${failed.message}`;
      const err = new Error(`GitHub does not show pull request #${number} merged after ${timeoutMs / 1000} s${lastRead}`);
      throw err;
    }
    await sleep(intervalMs);
  }
}

// awaitMergeCommit waits as watchPullRequest does for GitHub to show pull
// request number merged, and returns the commit GitHub shows it merged as.
export async function awaitMergeCommit(api, repository, { number, timeoutMs, intervalMs, now, sleep }) {
  const merged = pull => (pull.merged === true ? pull.merge_commit_sha : undefined);
  const merge = await watchPullRequest(api, repository, { number, timeoutMs, settled: merged, intervalMs, now, sleep });
  return merge;
}

// awaitPushedRelease waits for GitHub (api, github-api.mjs) to show the
// release PR the pushed commit sha, in checkout, merged into branch, if it
// merged one: a commit whose subject names a release PR (mergedPullRequestNumber)
// with the labels the config at sha gives. It returns that release PR's
// number once GitHub shows it merged as sha, and undefined for a commit that
// merged none, including one naming a release PR GitHub shows merged as
// another commit, or one that loses those labels while it waits, as a release
// PR make release-merge replaces does (release-merge.mjs). It throws when
// GitHub does not show the release PR merged within timeoutMs; intervalMs,
// now and sleep are awaitMergeCommit's.
export async function awaitPushedRelease(api, repository, { checkout, branch, sha, timeoutMs, intervalMs, now, sleep }) {
  const subject = execFileSync('git', ['-C', checkout, 'log', '-1', '--format=%s', sha], { encoding: 'utf8' }).trim();
  const number = mergedPullRequestNumber(subject);
  if (number === undefined) return undefined;
  const labels = releaseLabels(checkout, sha);
  const release = await isReleasePullRequest(api, repository, { number, branch, labels });
  if (!release) return undefined;
  const endpoint = `repos/${repository}/pulls/${number}`;
  const settled = pull => {
    if (!carriesLabels(api, endpoint, pull, { number, labels })) return { merge: undefined };
    if (pull.merged === true) return { merge: pull.merge_commit_sha };
    return undefined;
  };
  const { merge } = await watchPullRequest(api, repository, { number, timeoutMs, settled, intervalMs, now, sleep });
  if (merge !== sha) return undefined;
  return number;
}
