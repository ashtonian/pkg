// The go.work.sum lines a release requires (README.md, "go.work.sum"), and the
// checks that a release PR holds them before it merges and that its release
// commit holds them after.
import { execFileSync } from 'node:child_process';
import { posix } from 'node:path';
import { MANIFEST_PULL_REQUEST_TITLE_PATTERN } from 'release-please/build/src/manifest.js';
import { PullRequestTitle } from 'release-please/build/src/util/pull-request-title.js';
import { fetchBranchHead } from './first-parent.mjs';
import { goModSum, parseGoMod, parseGoWork, readGoSum } from './gomod.mjs';

const WORKSPACE = 'go.work';
export const WORKSPACE_SUMS = 'go.work.sum';
const MANIFEST = '.release-please-manifest.json';

// requiredSums returns a go.work.sum entry, {path, version, sum}, for each
// released module version that a workspace module's go.mod requires: the
// go.mod checksums the go command checks in workspace mode once the release
// is tagged. read(path) resolves to a file's content as the release leaves
// it, or undefined; releases are {path, version}, a release path and the
// version it is tagged at, without the v.
export async function requiredSums(read, releases) {
  const workspace = await read(WORKSPACE);
  if (workspace === undefined) return [];
  const released = new Map();
  for (const { path, version } of releases) {
    const goMod = await read(posix.join(path, 'go.mod'));
    if (goMod === undefined) continue;
    released.set(parseGoMod(goMod).module, { version: `v${version}`, sum: goModSum(goMod) });
  }
  const sums = new Map();
  for (const dir of parseGoWork(workspace)) {
    const path = posix.join(dir, 'go.mod');
    if (path.startsWith('../') || posix.isAbsolute(path)) continue;
    const goMod = await read(path);
    if (goMod === undefined) continue;
    for (const [module, version] of parseGoMod(goMod).requires) {
      const release = released.get(module);
      if (release?.version === version) sums.set(module, { path: module, version: `${version}/go.mod`, sum: release.sum });
    }
  }
  return [...sums.values()];
}

// releasesBetween returns the release paths whose version two manifests'
// contents differ in, each {path, version} at the later one's version.
export function releasesBetween(before, after) {
  const was = JSON.parse(before ?? '{}');
  return Object.entries(JSON.parse(after)).filter(([path, version]) => was[path] !== version).map(([path, version]) => ({ path, version }));
}

// corrections compares go.work.sum's content with the entries it must hold:
// the lines to add, and the other lines it holds for those versions.
export function corrections(workSum, sums) {
  const entries = readGoSum(workSum ?? '', WORKSPACE_SUMS);
  const add = [];
  const remove = [];
  for (const { path, version, sum } of sums) {
    const held = entries.get(`${path} ${version}`)?.sums ?? [];
    if (!held.includes(sum)) add.push(`${path} ${version} ${sum}`);
    // The go command refuses any other h1: checksum for the version.
    remove.push(...held.filter(other => other !== sum).map(other => `${path} ${version} ${other}`));
  }
  return { add, remove };
}

// releaseTitle is the release PR's title on branch, which release-please
// gives its commit and the merge's subject starts with: the one the merge
// plugin's PullRequestTitle.ofComponentTargetBranchVersion renders for the
// combined PR, built here with a logger that drops its warnings about the
// pattern's unused parts.
export function releaseTitle(config, branch) {
  return new PullRequestTitle({
    targetBranch: branch,
    pullRequestTitlePattern: config['group-pull-request-title-pattern'] ?? MANIFEST_PULL_REQUEST_TITLE_PATTERN,
    componentNoSpace: config['component-no-space'],
    logger: quiet,
  }).toString();
}

const quiet = { error() {}, warn() {}, info() {}, debug() {}, trace() {} };

const gitIn = repoDir => (...args) => execFileSync('git', ['-C', repoDir, ...args], { encoding: 'utf8', maxBuffer: 64 << 20 });

// treeReader reads a commit's files by repository path; a path the commit
// lacks reads as undefined.
export function treeReader(repoDir, commit) {
  const git = gitIn(repoDir);
  const paths = new Set(git('ls-tree', '-r', '--full-tree', '--name-only', '-z', commit).split('\0'));
  return async path => (paths.has(path) ? git('show', `${commit}:${path}`) : undefined);
}

// The go.work.sum entries the commit's release requires, against its
// parent's manifest, and the corrections its go.work.sum needs.
async function releaseSums(repoDir, commit, parent) {
  const git = gitIn(repoDir);
  const read = treeReader(repoDir, commit);
  const parentManifest = await treeReader(repoDir, parent)(MANIFEST);
  const releases = releasesBetween(parentManifest, await read(MANIFEST));
  const sums = await requiredSums(read, releases);
  return { sums, releases, ...corrections(await read(WORKSPACE_SUMS), sums), commit: git('rev-parse', commit).trim() };
}

// checkReleasePullRequest checks a release PR's head before it merges. A
// head that is not one (not a single commit whose message is the release
// title) has nothing to check. A release PR's head must have the target
// branch, as the remote has it now, among its ancestors: a release PR built
// before the branch's last push may tag go.mod files other than those its
// go.work.sum lines were computed from. Its go.work.sum must then hold the
// lines its release requires.
export async function checkReleasePullRequest(repoDir, { head = 'HEAD', remote = 'origin', branch = 'main', title }) {
  const git = gitIn(repoDir);
  const [parents, message] = git('log', '-1', '--format=%P%x00%B', head).split('\0');
  const sha = git('rev-parse', head).trim();
  if (parents.split(' ').filter(Boolean).length !== 1 || message.trim() !== title) return { checked: false, head: sha };
  const target = fetchBranchHead(repoDir, remote, branch);
  try {
    git('merge-base', '--is-ancestor', target, sha);
  } catch (err) {
    // Exit status 1 is the answer no; anything else is an error.
    if (err.status !== 1) throw err;
    return { checked: true, head: sha, target, behind: true };
  }
  return { checked: true, head: sha, target, behind: false, ...(await releaseSums(repoDir, sha, `${sha}^`)) };
}

// checkReleaseCommit checks a release commit, the release PR's merge, after
// its release is tagged: its go.work.sum must hold the lines that the go.mod
// files its tags serve require. The release is what the merge changed in the
// manifest against its first parent.
export async function checkReleaseCommit(repoDir, commit) {
  return releaseSums(repoDir, commit, `${commit}^1`);
}
