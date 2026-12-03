// The merge of a release PR as release-please tags it: it lists the merged
// pull requests that carry its labels, so a release is tagged only once
// GitHub shows its release PR merged. make release-merge merges by pushing
// the merge commit, and GitHub marks a pull request merged by a push a few
// seconds after the push lands (2.5 s measured, #478), so the run the push
// starts can list merged pull requests before then. These wait for it.
import { execFileSync } from 'node:child_process';
import { DEFAULT_LABELS } from 'release-please/build/src/manifest.js';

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
  if (pull.number !== number || !Array.isArray(pull.labels)) throw new Error(`GET ${api.url(endpoint)}: the answer is not pull request #${number} with its labels`);
  const names = pull.labels.map(label => label?.name);
  const release = pull.base?.ref === branch && labels.every(label => names.includes(label));
  return release;
}

// How often a wait for a merge reads the pull request.
export const MERGED_POLL_MS = 1000;

// parseMergedWait is --merged-wait's seconds, a whole number from 1, in
// milliseconds: the bound on waiting for GitHub to show a pushed merge.
export function parseMergedWait(seconds) {
  if (!/^[1-9]\d*$/.test(seconds ?? '')) throw new Error(`--merged-wait must be a whole number of seconds from 1, got ${JSON.stringify(seconds)}`);
  const ms = Number(seconds) * 1000;
  return ms;
}

// awaitMergeCommit reads pull request number from GitHub (api,
// github-api.mjs) every intervalMs until GitHub shows it merged, and returns
// the commit GitHub shows it merged as; it throws when GitHub does not within
// timeoutMs. now and sleep are the clock it reads and waits on.
export async function awaitMergeCommit(api, repository, { number, timeoutMs, intervalMs = MERGED_POLL_MS, now = Date.now, sleep = ms => new Promise(resolve => setTimeout(resolve, ms)) }) {
  const endpoint = `repos/${repository}/pulls/${number}`;
  const deadline = now() + timeoutMs;
  for (;;) {
    const pull = await api.get(endpoint);
    if (pull?.number !== number) throw new Error(`GET ${api.url(endpoint)}: the answer is not pull request #${number}`);
    if (pull.merged === true) {
      if (typeof pull.merge_commit_sha !== 'string') throw new Error(`GET ${api.url(endpoint)}: pull request #${number} is merged with no merge commit`);
      return pull.merge_commit_sha;
    }
    if (now() >= deadline) {
      const err = new Error(`GitHub does not show pull request #${number} merged after ${timeoutMs / 1000} s`);
      throw err;
    }
    await sleep(intervalMs);
  }
}

// awaitPushedRelease waits for GitHub (api, github-api.mjs) to show the
// release PR the pushed commit sha, in checkout, merged into branch, if it
// merged one: a commit whose subject names a release PR (mergedPullRequestNumber)
// with the labels the config at sha gives. It returns that release PR's
// number once GitHub shows it merged as sha, and undefined for a commit that
// merged none, including one naming a release PR GitHub shows merged as
// another commit. It throws when GitHub does not show the release PR merged
// within timeoutMs; intervalMs, now and sleep are awaitMergeCommit's.
export async function awaitPushedRelease(api, repository, { checkout, branch, sha, timeoutMs, intervalMs, now, sleep }) {
  const subject = execFileSync('git', ['-C', checkout, 'log', '-1', '--format=%s', sha], { encoding: 'utf8' }).trim();
  const number = mergedPullRequestNumber(subject);
  if (number === undefined) return undefined;
  const labels = releaseLabels(checkout, sha);
  const release = await isReleasePullRequest(api, repository, { number, branch, labels });
  if (!release) return undefined;
  const merge = await awaitMergeCommit(api, repository, { number, timeoutMs, intervalMs, now, sleep });
  if (merge !== sha) return undefined;
  return number;
}
