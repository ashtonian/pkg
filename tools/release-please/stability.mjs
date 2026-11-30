// What a pull request may change of what the repository has released
// (quarry/docs/stability.md, "How CI holds the tiers"): a released Go
// module's API breaks only in a pull request release-please will release
// that module from as breaking, and quarry's ledgers of what clients and
// databases hold take back nothing its latest release recorded.
// check-stability.mjs runs it; README.md describes each rule.
import { spawnSync } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { GitHub } from 'release-please';
import { parseConventionalCommits } from 'release-please/build/src/commit.js';
import { FileNotFoundError } from 'release-please/build/src/errors/index.js';
import { commitMessages, filesByCommit, gitIn, readPullRequestHistory, refuseShallow } from './first-parent.mjs';
import { runnerManifest } from './manifest.mjs';
import { commitsByPath, FirstParentPlugin } from './plugin.mjs';
import { latestRelease } from './publication.mjs';
import { treeReader } from './release-sums.mjs';

// PULL_REQUEST_MERGE stands for the merge commit GitHub will make of the pull
// request, which does not exist yet.
export const PULL_REQUEST_MERGE = '0'.repeat(40);

// The branch release-please releases from.
const BRANCH = 'main';

// release-please logs what the plugins warn about; the check reports its own.
const quiet = { error() {}, warn() {}, info() {}, debug() {}, trace() {} };

// mergeMessage is the pull request's merge commit message as the repository's
// merge settings write it: its title and number, and no body.
export function mergeMessage({ title, number }) {
  if (number === undefined) return title;
  return `${title} (#${number})`;
}

// listedCommits returns what release-please will list of the pull request
// {base, head, title, number, body} once it is merged, newest first, as its
// GraphQL commit history gives it: the merge, with the pull request's files,
// then each commit head brings, with the files it changed from its first
// parent, a rename by its new path. Each carries the pull request, so its
// commit override stands in for each.
export function listedCommits(repoDir, { base, head, title, number, body }) {
  const git = gitIn(repoDir);
  const files = git('diff', '--name-only', '-z', '--find-renames', `${base}...${head}`).split('\0').filter(Boolean);
  const associated = { number: number ?? 0, title, body, labels: [], files, mergeCommitOid: PULL_REQUEST_MERGE };
  const commits = [{ sha: PULL_REQUEST_MERGE, message: mergeMessage({ title, number }), files, pullRequest: { ...associated, sha: PULL_REQUEST_MERGE } }];
  const range = `${base}..${head}`;
  const changed = filesByCommit(git, '--find-renames', '--diff-merges=first-parent', range);
  for (const [sha, message] of commitMessages(repoDir, range)) {
    commits.push({ sha, message, files: changed.get(sha) ?? [], pullRequest: { ...associated, sha } });
  }
  return commits;
}

// treeGitHub is release-please's GitHub reading the config and manifest
// files Manifest.fromManifest loads from treeish.
function treeGitHub(repoDir, treeish) {
  const read = treeReader(repoDir, treeish);
  const github = Object.assign(Object.create(GitHub.prototype), {
    repository: { owner: 'local', repo: path.basename(repoDir), defaultBranch: BRANCH },
    logger: quiet,
    async getFileContentsOnBranch(file) {
      const text = await read(file);
      if (text === undefined) throw new FileNotFoundError(file);
      return { sha: '', content: Buffer.from(text).toString('base64'), parsedContent: text, mode: '100644' };
    },
  });
  return github;
}

// releaseReading reads the pull request as release-please will once it is
// merged: the runner's config and plugins at head, first-parent among them,
// over the commits it will list. It returns each release path those commits
// reach, mapped to {breaking}, whether release-please releases the path from
// them as breaking, and {changed}, whether the pull request's own files
// reach the path.
export async function releaseReading(repoDir, pullRequest, { configFile, manifestFile }) {
  const { base, head } = pullRequest;
  const history = readPullRequestHistory(repoDir, { base, head, merge: PULL_REQUEST_MERGE, message: mergeMessage(pullRequest) });
  const github = treeGitHub(repoDir, head);
  const manifest = await runnerManifest(github, BRANCH, { configFile, manifestFile, history, warn: () => {} });
  const listed = commitsByPath(listedCommits(repoDir, pullRequest), manifest.repositoryConfig);
  // first-parent keys each path's commits in preconfigure, which the other
  // plugins' preconfigure need not run for: they build release PRs.
  const firstParent = manifest.plugins.find(plugin => plugin instanceof FirstParentPlugin);
  await firstParent.preconfigure({}, listed, {});
  const reading = new Map();
  for (const [releasePath, commits] of Object.entries(listed)) {
    if (commits.length === 0) continue;
    // As Manifest.buildPullRequests reads each path's commits.
    let read = parseConventionalCommits(commits, quiet);
    for (const plugin of manifest.plugins) read = plugin.processCommits(read);
    const breaking = read.some(commit => commit.breaking);
    const changed = commits.some(commit => commit.sha === PULL_REQUEST_MERGE);
    reading.set(releasePath, { breaking, changed });
  }
  return reading;
}

// Worktrees checks commits out below scratch, each once, and removes them on
// close.
export class Worktrees {
  constructor(repoDir, scratch) {
    this.repoDir = repoDir;
    this.scratch = scratch;
    this.dirs = new Map();
  }

  at(commit) {
    const existing = this.dirs.get(commit);
    if (existing !== undefined) return existing;
    const dir = path.join(this.scratch, `worktree-${commit}`);
    gitIn(this.repoDir)('worktree', 'add', '--quiet', '--detach', dir, commit);
    this.dirs.set(commit, dir);
    return dir;
  }

  close() {
    for (const dir of this.dirs.values()) {
      spawnSync('git', ['-C', this.repoDir, 'worktree', 'remove', '--force', dir], { stdio: 'ignore' });
    }
    this.dirs.clear();
    spawnSync('git', ['-C', this.repoDir, 'worktree', 'prune'], { stdio: 'ignore' });
  }
}

const APICOMPAT_DIR = fileURLToPath(new URL('../apicompat/', import.meta.url));

// apicompatTool returns compare(oldDir, newDir), tools/apicompat's report on
// the module in two checkouts, building the tool into scratch on first use.
export function apicompatTool(scratch, { timeoutMs = 20 * 60_000 } = {}) {
  let binary;
  return (oldDir, newDir) => {
    if (binary === undefined) {
      const built = path.join(scratch, 'apicompat');
      const build = spawnSync('go', ['build', '-o', built, '.'], { cwd: APICOMPAT_DIR, env: { ...process.env, GOWORK: 'off' }, encoding: 'utf8', timeout: timeoutMs });
      if (build.status !== 0) throw new Error(`building tools/apicompat: ${(build.stderr ?? '').trim() || build.error?.message || `exit ${build.status}`}`);
      binary = built;
    }
    const run = spawnSync(binary, ['-old', oldDir, '-new', newDir], { encoding: 'utf8', maxBuffer: 64 << 20, timeout: timeoutMs });
    if (run.status !== 0 && run.status !== 1) {
      throw new Error(`apicompat -old ${oldDir} -new ${newDir}: ${(run.stderr ?? '').trim() || run.error?.message || `exit ${run.status}`}`);
    }
    const report = JSON.parse(run.stdout);
    return report;
  };
}

// changeKey is what an apidiff message names: the object or package before
// its first ": ".
function changeKey(message) {
  const separator = message.indexOf(': ');
  if (separator < 0) return message;
  return message.slice(0, separator);
}

// apiProblems compares, for each released Go module the pull request's
// files reach, the module at the merge base with head, and keeps the
// incompatible changes that are incompatible with the module's latest
// release too: one that takes back only what no release shipped breaks no
// importer. Each module whose changes remain and that release-please will not
// release as breaking is a problem {path, tag, breaks}; notes say what was
// compared and why a module was not.
export async function apiProblems(repoDir, pullRequest, reading, { compare, worktrees }) {
  const { base, head } = pullRequest;
  const git = gitIn(repoDir);
  const atHead = treeReader(repoDir, head);
  const mergeBase = git('merge-base', base, head).trim();
  const problems = [];
  const notes = [];
  for (const [releasePath, { breaking, changed }] of reading) {
    if (!changed) continue;
    const goMod = await atHead(`${releasePath}/go.mod`);
    if (goMod === undefined) continue;
    const release = latestRelease(repoDir, releasePath, base);
    if (release === undefined) {
      notes.push(`${releasePath} has no release yet, so its API has none to hold to`);
      continue;
    }
    const releasedGoMod = await treeReader(repoDir, release.commit)(`${releasePath}/go.mod`);
    if (releasedGoMod === undefined) {
      notes.push(`${releasePath} is no Go module at ${release.tag}, so its API has none to hold to`);
      continue;
    }
    const headDir = path.join(worktrees.at(head), releasePath);
    const sinceRelease = compare(path.join(worktrees.at(release.commit), releasePath), headDir);
    if (sinceRelease.old.module !== sinceRelease.new.module) {
      notes.push(`${releasePath} is module ${sinceRelease.new.module}, ${release.tag} was ${sinceRelease.old.module}: a new module path has no release to hold to`);
      continue;
    }
    let fromBase = sinceRelease;
    const baseGoMod = await treeReader(repoDir, mergeBase)(`${releasePath}/go.mod`);
    if (mergeBase !== release.commit && baseGoMod !== undefined) {
      fromBase = compare(path.join(worktrees.at(mergeBase), releasePath), headDir);
    }
    const released = new Set(sinceRelease.incompatible.map(changeKey));
    const breaks = fromBase.incompatible.filter(change => released.has(changeKey(change)));
    if (breaks.length === 0) {
      notes.push(`${releasePath}: no incompatible API change against ${release.tag}`);
      continue;
    }
    if (breaking) {
      notes.push(`${releasePath}: ${breaks.length} incompatible API ${breaks.length === 1 ? 'change' : 'changes'} against ${release.tag}, which release-please releases as breaking`);
      continue;
    }
    problems.push({ path: releasePath, tag: release.tag, breaks });
  }
  return { problems, notes };
}

// quarry's ledgers (quarry/docs/stability.md, Tier 1): files its tests hold
// its code to, which a release may extend but never take back. They are held
// to quarry's latest release.
export const LEDGER_PATH = 'quarry';
export const ERROR_CODES = 'quarry/testdata/error_codes.json';
export const RETIRED_CODES = 'quarry/testdata/retired_error_codes.json';
export const WIRE_ENVELOPES = 'quarry/testdata/wire_envelopes.json';

// errorCodeProblems holds current's error codes, {catalog, retired} lists of
// {code, status}, to released's, tag's: a code released in the catalog stays
// with its status, in the catalog or among the retired, and a retired code
// stays retired with its status.
export function errorCodeProblems(released, current, tag) {
  const now = new Map();
  for (const { code, status } of current.catalog) now.set(code, { status, retired: false });
  for (const { code, status } of current.retired) now.set(code, { status, retired: true });
  const problems = [];
  for (const { code, status } of released.catalog) {
    const found = now.get(code);
    if (found === undefined) {
      problems.push(`${code} (${status}) is in ${tag}'s error catalog and is gone: keep it, or retire it in ${RETIRED_CODES} with its status`);
      continue;
    }
    if (found.status !== status) {
      problems.push(`${code} answered ${status} in ${tag} and answers ${found.status} now: a code keeps its status, so the new answer takes a new code`);
    }
  }
  for (const { code, status } of released.retired) {
    const found = now.get(code);
    if (found === undefined || !found.retired) {
      problems.push(`${code} is retired in ${tag} and ${found === undefined ? `is no longer in ${RETIRED_CODES}` : 'is in the catalog again'}: a retired code is never reused`);
      continue;
    }
    if (found.status !== status) {
      problems.push(`${code} was retired at ${status} in ${tag} and is listed at ${found.status} now: a retired code keeps the status it was raised with`);
    }
  }
  return problems;
}

// envelopeProblems holds current's wire envelopes, by envelope each member's
// path and JSON types, to released's, tag's: a released member stays, with
// its JSON types.
export function envelopeProblems(released, current, tag) {
  const problems = [];
  for (const [envelope, members] of Object.entries(released)) {
    for (const [member, types] of Object.entries(members)) {
      const now = current[envelope]?.[member];
      if (now === undefined) {
        problems.push(`the ${envelope} envelope's ${member} is in ${tag} and is gone: a released member stays`);
        continue;
      }
      const same = now.length === types.length && types.every(type => now.includes(type));
      if (!same) {
        problems.push(`the ${envelope} envelope's ${member} was ${types.join('|')} in ${tag} and is ${now.join('|')} now: a released member keeps its JSON types`);
      }
    }
  }
  return problems;
}

// readLedger parses file at a commit through read, a treeReader; a file the
// commit lacks reads as fallback.
async function readLedger(read, file, at, fallback) {
  const text = await read(file);
  if (text === undefined) return fallback;
  try {
    return JSON.parse(text);
  } catch (error) {
    throw new Error(`reading ${file} at ${at}: ${error.message}`);
  }
}

// ledgerProblems holds the ledgers at head to quarry's latest release before
// base. It returns {problems, notes}, each problem a phrase.
export async function ledgerProblems(repoDir, { base, head }) {
  const release = latestRelease(repoDir, LEDGER_PATH, base);
  if (release === undefined) {
    return { problems: [], notes: [`${LEDGER_PATH} has no release yet, so its ledgers have none to hold to`] };
  }
  const atRelease = treeReader(repoDir, release.commit);
  const atHead = treeReader(repoDir, head);
  const problems = [];
  const notes = [];
  const releasedCodes = await readLedger(atRelease, ERROR_CODES, release.tag, undefined);
  if (releasedCodes === undefined) {
    notes.push(`${release.tag} has no ${ERROR_CODES}, so the error codes have none to hold to`);
  } else {
    const released = { catalog: releasedCodes, retired: await readLedger(atRelease, RETIRED_CODES, release.tag, []) };
    const current = { catalog: await readLedger(atHead, ERROR_CODES, head, []), retired: await readLedger(atHead, RETIRED_CODES, head, []) };
    problems.push(...errorCodeProblems(released, current, release.tag));
  }
  const releasedEnvelopes = await readLedger(atRelease, WIRE_ENVELOPES, release.tag, undefined);
  if (releasedEnvelopes === undefined) {
    notes.push(`${release.tag} has no ${WIRE_ENVELOPES}, so the wire envelopes have none to hold to`);
  } else {
    const currentEnvelopes = await readLedger(atHead, WIRE_ENVELOPES, head, {});
    problems.push(...envelopeProblems(releasedEnvelopes, currentEnvelopes, release.tag));
  }
  return { problems, notes };
}

// checkStability runs both checks on the pull request {base, head, title,
// number, body}. compare is apicompatTool's, and worktrees a Worktrees the
// caller closes. It returns {api, ledgers, notes}: apiProblems' problems,
// ledgerProblems' and every note.
export async function checkStability(repoDir, pullRequest, { configFile, manifestFile, compare, worktrees }) {
  refuseShallow(repoDir, `checking ${pullRequest.base}..${pullRequest.head} needs the whole history`);
  const reading = await releaseReading(repoDir, pullRequest, { configFile, manifestFile });
  const api = await apiProblems(repoDir, pullRequest, reading, { compare, worktrees });
  const ledgers = await ledgerProblems(repoDir, pullRequest);
  return { api: api.problems, ledgers: ledgers.problems, notes: [...api.notes, ...ledgers.notes] };
}
