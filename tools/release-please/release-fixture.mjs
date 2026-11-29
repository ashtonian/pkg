// A workspace as this repository's, for the tests of the release PR and
// release commit checks: a core module released with a provider whose go.mod
// pins it, on main in a remote, the release PR's branch release-please
// builds there, clones, and GitHub's view of each commit, which the release
// PR check reads from GitHub's API: in memory (api) or from a local server
// (run).
import { execFileSync, spawn, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { fakeApi } from './fake-api.mjs';
import { goModSum } from './gomod.mjs';
import { githubApi } from './github-api.mjs';
import { DEFAULT_RELEASE_PLEASE_AUTHOR, RELEASE_PLEASE_AUTHOR_VARIABLE, WEB_FLOW } from './release-sums.mjs';

export const CHECK_CLI = fileURLToPath(new URL('check-release-sums.mjs', import.meta.url));
export const TITLE = 'chore: release main';
// release-please's branch for main's release PR.
export const RELEASE_BRANCH = 'release-please--branches--main';
export const REPOSITORY = 'owner/repo';
export const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_SYSTEM: '/dev/null', GITHUB_ACTIONS: '' };
for (const name of [RELEASE_PLEASE_AUTHOR_VARIABLE, 'GITHUB_REPOSITORY', 'GITHUB_TOKEN', 'GITHUB_API_URL']) delete env[name];

export const CORE = 'module example.com/r/core\n\ngo 1.27.0\n';
export const provider = version => `module example.com/r/provider\n\ngo 1.27.0\n\nrequire example.com/r/core v${version} // x-release-please-version\n`;
export const line = (version, goMod) => `example.com/r/core v${version}/go.mod ${goModSum(goMod)}\n`;
export const manifest = version => `${JSON.stringify({ core: version, provider: version })}\n`;

// Who GitHub says made a commit: its author's and committer's accounts (null
// for none), and whether it verified the commit's signature.
export const made = (author, committer, verified = committer === WEB_FLOW) => ({ author, committer, verified });
// A commit the repository's owner pushed from a clone.
export const BY_HAND = made('owner', 'owner');
// release-please's, through the GITHUB_TOKEN: GitHub authors it as the
// token's account, commits it itself and signs it.
export const RELEASE_PLEASE = made(DEFAULT_RELEASE_PLEASE_AUTHOR, WEB_FLOW);

// The open release PR the pulls API lists at head.
export const PULL_NUMBER = 7;
export const pullRequest = (head, number = PULL_NUMBER) => ({ number, title: TITLE, head: { ref: RELEASE_BRANCH, sha: head }, base: { ref: 'main' } });

export function scratch(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'release-sums-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const gitAt = repo => (...args) => execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.com', ...args], { encoding: 'utf8', env }).trim();
  const work = path.join(dir, 'work');
  fs.mkdirSync(work);
  const git = gitAt(work);
  git('init', '-q', '-b', 'main');

  // GitHub's view of each commit, by its SHA; a commit not in it is one
  // pushed by hand. variable is the RELEASE_PLEASE_AUTHOR repository
  // variable, unset when undefined; pulls, when set, the open release PRs
  // the pulls API lists, else PULL_NUMBER at the remote's release branch
  // while it has one; and status, when set, answers every request with it.
  const views = new Map();
  const github = { variable: undefined, pulls: undefined, status: undefined };
  const madeBy = (sha, view) => views.set(sha, view);
  const answer = url => {
    if (github.status !== undefined) return { status: github.status, body: {} };
    const commit = new RegExp(`^/repos/${REPOSITORY}/commits/([0-9a-f]{40})$`).exec(url.pathname);
    if (commit) {
      const { author, committer, verified } = views.get(commit[1]) ?? BY_HAND;
      // The names and emails git recorded, as whoever made the commit wrote them.
      const [authorName, authorEmail, committerName, committerEmail] = git('log', '-1', '--format=%an%x00%ae%x00%cn%x00%ce', commit[1]).split('\0');
      return {
        body: {
          sha: commit[1],
          // null for an email no GitHub account has.
          author: author && { login: author },
          committer: committer && { login: committer },
          commit: {
            author: { name: authorName, email: authorEmail },
            committer: { name: committerName, email: committerEmail },
            verification: { verified, reason: verified ? 'valid' : 'unsigned' },
          },
        },
      };
    }
    if (url.pathname === `/repos/${REPOSITORY}/pulls`) {
      const query = Object.fromEntries(url.searchParams);
      const owner = REPOSITORY.split('/')[0];
      if (query.state !== 'open' || query.head !== `${owner}:${RELEASE_BRANCH}` || query.base !== 'main') return { body: [] };
      if (github.pulls !== undefined) return { body: github.pulls };
      const head = gitAt(dir)('--git-dir', remote, 'for-each-ref', '--format=%(objectname)', `refs/heads/${RELEASE_BRANCH}`);
      return { body: head === '' ? [] : [pullRequest(head)] };
    }
    if (url.pathname === `/repos/${REPOSITORY}/actions/variables/${RELEASE_PLEASE_AUTHOR_VARIABLE}` && github.variable !== undefined) {
      return { body: { name: RELEASE_PLEASE_AUTHOR_VARIABLE, value: github.variable } };
    }
    return { status: 404, body: { message: 'Not Found' } };
  };
  // GitHub's API in memory, for the checks called directly.
  const api = githubApi({
    apiUrl: 'https://api.test',
    fetchImpl: async url => {
      const { status = 200, body } = answer(new URL(url));
      return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
    },
  });

  // Commits files with message, made as view says; author, 'name <email>',
  // is the identity git records, t's unless given.
  const commit = (files, message, view = BY_HAND, { author } = {}) => {
    for (const [name, content] of Object.entries(files)) {
      fs.mkdirSync(path.dirname(path.join(work, name)), { recursive: true });
      fs.writeFileSync(path.join(work, name), content);
      git('add', name);
    }
    git('commit', '-q', '-m', message, ...(author ? [`--author=${author}`] : []));
    const sha = git('rev-parse', 'HEAD');
    madeBy(sha, view);
    return sha;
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
  // checksum). files replace or add to what it changes; view is who made it.
  const releasePullRequest = ({ sum = goModSum(CORE), files = {}, view = RELEASE_PLEASE } = {}) => {
    git('switch', '-q', '-C', RELEASE_BRANCH, 'main');
    const head = commit({
      '.release-please-manifest.json': manifest('0.2.0'),
      'provider/go.mod': provider('0.2.0'),
      'go.work.sum': `${line('0.1.0', CORE)}example.com/r/core v0.2.0/go.mod ${sum}\n`,
      ...files,
    }, TITLE, view);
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
  // check-release-sums.mjs's release commit checks, which read no API.
  const cli = (repo, ...args) => spawnSync('node', [CHECK_CLI, '--checkout', repo, ...args], { encoding: 'utf8', env });
  // A script run against GitHub's API on a local server, as REPOSITORY,
  // with extra in its environment.
  let server;
  const run = async (script, args, extra = {}) => {
    server ??= fakeApi(t, answer);
    const { apiUrl } = await server;
    const child = spawn('node', [script, ...args], { env: { ...env, GITHUB_API_URL: apiUrl, GITHUB_REPOSITORY: REPOSITORY, GITHUB_TOKEN: 'token', ...extra } });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', chunk => { stdout += chunk; });
    child.stderr.on('data', chunk => { stderr += chunk; });
    const status = await new Promise(resolve => child.on('close', resolve));
    return { status, stdout, stderr };
  };
  // make release-pr-check's check of the release PR from a clone.
  const prCheck = (repo, args = [], extra = {}) => run(CHECK_CLI, ['--checkout', repo, '--pull-request', ...args], extra);
  return { git, commit, madeBy, github, api, base, releasePullRequest, push, changeCore, CHANGED, clone, cli, run, prCheck, remote, work };
}
