// A workspace as this repository's, for the tests of the release PR and
// release commit checks and of make release-merge: a core module released
// with a provider whose go.mod pins it, on main in a remote, the release
// PR's branch release-please builds there, clones, and GitHub's API as those
// read and write it: each commit, the release PR, and workflow runs, in
// memory (api) or from a local server (run).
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

// Identities git records. GitHub's API reports a commit's author and
// committer accounts by the emails recorded, whoever wrote them, so a clone
// can claim any account's; only the signature GitHub verified tells who made it.
export const OWNER = { name: 'owner', email: 'owner@example.com' };
export const NO_ACCOUNT = { name: 't', email: 't@example.com' };
export const RELEASE_PLEASE_IDENTITY = { name: DEFAULT_RELEASE_PLEASE_AUTHOR, email: '41898282+github-actions[bot]@users.noreply.github.com' };
export const GITHUB = { name: 'GitHub', email: 'noreply@github.com' };
export const APP = { name: 'release-app[bot]', email: '1+release-app[bot]@users.noreply.github.com' };
// The account GitHub links each email to; one not here has none.
const ACCOUNTS = new Map([
  [OWNER.email, 'owner'],
  [RELEASE_PLEASE_IDENTITY.email, DEFAULT_RELEASE_PLEASE_AUTHOR],
  [GITHUB.email, WEB_FLOW],
  [APP.email, APP.name],
]);

// How a commit was made, as the author and committer git records and
// whether GitHub signed it: a clone writes any identities and signs none, and
// GitHub commits what it makes itself, as web-flow, and signs it.
export const byClone = (author, committer) => ({ author, committer, byGitHub: false });
export const byGitHub = author => ({ author, committer: GITHUB, byGitHub: true });
// A commit the repository's owner pushed from a clone.
export const BY_HAND = byClone(OWNER, OWNER);
// release-please's, through the GITHUB_TOKEN: GitHub authors it as the
// token's account, commits it itself and signs it.
export const RELEASE_PLEASE = byGitHub(RELEASE_PLEASE_IDENTITY);

// The open release PR the pulls API lists at head, with release-please's
// label, and its description: the notes release-please tags it with.
export const PULL_NUMBER = 7;
export const RELEASE_LABEL = 'autorelease: pending';
export const RELEASE_NOTES = ':robot: I have created a release *beep* *boop*\n---\n\n## 0.2.0\n';
export const pullRequest = (head, { number = PULL_NUMBER, labels = [RELEASE_LABEL] } = {}) => ({
  number,
  title: TITLE,
  head: { ref: RELEASE_BRANCH, sha: head },
  base: { ref: 'main' },
  labels: labels.map(name => ({ name })),
});

export function scratch(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'release-sums-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const gitAt = repo => (...args) => execFileSync('git', ['-C', repo, '-c', `user.name=${OWNER.name}`, '-c', `user.email=${OWNER.email}`, ...args], { encoding: 'utf8', env }).trim();
  const work = path.join(dir, 'work');
  fs.mkdirSync(work);
  const git = gitAt(work);
  git('init', '-q', '-b', 'main');

  // The commits GitHub made, by SHA; any other was pushed from a clone.
  const madeByGitHub = new Set();
  // What GitHub answers: variable is the RELEASE_PLEASE_AUTHOR repository
  // variable, unset when undefined; pulls, when set, the open release PRs
  // the pulls API lists, else the open ones of those below; status, when
  // set, answers every request with it;
  // rewrite, when set, takes each request's URL and {status, body} and
  // returns the answer given instead; refuse, when set, takes each request's
  // URL and {method, body} and returns an answer to give before GitHub acts
  // on the request, or undefined to let it; handles is the order GitHub takes
  // moves of main and of the release branch in (below); and runs are the
  // Actions runs the runs API lists, each {workflow (its file), id, status,
  // event, head_branch}.
  const github = { variable: undefined, pulls: undefined, status: undefined, rewrite: undefined, refuse: undefined, handles: 'main first', runs: [] };

  // The pull requests from the release branch into main, by number, as
  // GitHub keeps them: release PR PULL_NUMBER once releasePullRequest builds
  // it, and any opened since (POST pulls). GitHub handles a push after it
  // lands, so each read takes in the moves since the last: an open pull
  // request follows its branch, is closed when the branch is deleted, and is
  // merged once main's first-parent chain has a merge of its head, as that
  // merge. A read that finds both a move of the branch and a merge of the
  // head it had takes them in github.handles order: 'main first' merges it,
  // as GitHub mostly handles one push that merges a pull request and deletes
  // its branch; 'branch first' takes the branch's move first, as GitHub did
  // with v0.28.0's release (#588), which closes it unmerged when the branch
  // was deleted, for good.
  const pulls = new Map();
  const openPull = (number, head, { title = TITLE, body = RELEASE_NOTES, labels = [RELEASE_LABEL] } = {}) => {
    pulls.set(number, { number, state: 'open', merged: false, mergeCommit: undefined, head, title, body, labels: [...labels] });
  };
  const remoteHead = () => remoteGit('for-each-ref', '--format=%(objectname)', `refs/heads/${RELEASE_BRANCH}`) || undefined;
  const mergeOf = head => remoteGit('rev-list', '--first-parent', '--merges', '--parents', 'main').split('\n')
    .map(line => line.split(' ')).find(([, , second]) => second === head)?.[0];
  const inMain = commit => spawnSync('git', ['--git-dir', remote, 'merge-base', '--is-ancestor', commit, 'main']).status === 0;
  const settle = pull => {
    const followBranch = () => {
      const tip = remoteHead();
      if (tip === undefined) pull.state = 'closed';
      else pull.head = tip;
    };
    const followMain = () => {
      const merge = mergeOf(pull.head);
      if (merge !== undefined) Object.assign(pull, { state: 'closed', merged: true, mergeCommit: merge });
    };
    const order = github.handles === 'branch first' ? [followBranch, followMain] : [followMain, followBranch];
    for (const step of order) {
      if (pull.state === 'open') step();
    }
    return pull;
  };
  // A pull request as the API shows it. An open one's merge_commit_sha is
  // GitHub's test merge, never on main.
  const pullBody = pull => ({
    number: pull.number,
    state: pull.state,
    title: pull.title,
    body: pull.body,
    head: { ref: RELEASE_BRANCH, sha: pull.head },
    base: { ref: 'main' },
    labels: pull.labels.map(name => ({ name })),
    merged: pull.merged,
    merge_commit_sha: pull.mergeCommit ?? 'f'.repeat(40),
  });
  // GitHub's answer to opening a pull request: refused while one is open from
  // the branch, or when the branch holds no commit main lacks.
  const createPull = ({ title, head, base, body }) => {
    const open = [...pulls.values()].some(pull => settle(pull).state === 'open');
    const tip = remoteHead();
    if (head !== RELEASE_BRANCH || base !== 'main' || open || tip === undefined || inMain(tip)) {
      return { status: 422, body: { message: 'Validation Failed', errors: [{ resource: 'PullRequest', code: 'custom', message: open ? `A pull request already exists for owner:${head}.` : `No commits between ${base} and ${head}` }] } };
    }
    const number = Math.max(PULL_NUMBER, ...pulls.keys()) + 1;
    openPull(number, tip, { title, body, labels: [] });
    return { status: 201, body: pullBody(pulls.get(number)) };
  };
  // GitHub's answer to adding labels to, or removing label from, pull request number.
  const labelPull = (number, method, { add = [], label } = {}) => {
    const pull = pulls.get(number);
    if (pull === undefined) return { status: 404, body: { message: 'Not Found' } };
    if (method === 'DELETE') {
      if (!pull.labels.includes(label)) return { status: 404, body: { message: 'Label does not exist' } };
      pull.labels = pull.labels.filter(name => name !== label);
    } else {
      pull.labels = [...new Set([...pull.labels, ...add])];
    }
    return { body: pull.labels.map(name => ({ name })) };
  };
  // The runs the Actions API lists for workflow, as its query filters them.
  const workflowRuns = (workflow, query) => {
    const runs = github.runs.filter(run => run.workflow === workflow
      && (query.status === undefined || run.status === query.status)
      && (query.event === undefined || run.event === query.event)
      && (query.branch === undefined || run.head_branch === query.branch))
      .map(({ workflow: file, ...run }) => ({ ...run, path: `.github/workflows/${file}`, html_url: `https://github.com/${REPOSITORY}/actions/runs/${run.id}` }));
    return { total_count: runs.length, workflow_runs: runs };
  };

  const answer = (url, request = { method: 'GET' }) => {
    const refused = github.refuse?.(url, request);
    if (refused !== undefined) return refused;
    const given = githubAnswer(url, request);
    return github.rewrite ? github.rewrite(url, given) : given;
  };
  const githubAnswer = (url, { method, body }) => {
    if (github.status !== undefined) return { status: github.status, body: {} };
    const commit = new RegExp(`^/repos/${REPOSITORY}/commits/([0-9a-f]{40})$`).exec(url.pathname);
    if (commit) {
      const verified = madeByGitHub.has(commit[1]);
      // The names and emails git recorded, as whoever made the commit wrote them.
      const [authorName, authorEmail, committerName, committerEmail, parents] = remoteGit('log', '-1', '--format=%an%x00%ae%x00%cn%x00%ce%x00%P', commit[1]).split('\0');
      const account = email => (ACCOUNTS.has(email) ? { login: ACCOUNTS.get(email) } : null);
      return {
        body: {
          sha: commit[1],
          parents: parents.split(' ').filter(Boolean).map(sha => ({ sha })),
          author: account(authorEmail),
          committer: account(committerEmail),
          commit: {
            author: { name: authorName, email: authorEmail },
            committer: { name: committerName, email: committerEmail },
            verification: { verified, reason: verified ? 'valid' : 'unsigned' },
          },
        },
      };
    }
    const pullNumber = new RegExp(`^/repos/${REPOSITORY}/pulls/(\\d+)$`).exec(url.pathname);
    if (pullNumber && method === 'GET' && pulls.has(Number(pullNumber[1]))) return { body: pullBody(settle(pulls.get(Number(pullNumber[1])))) };
    if (url.pathname === `/repos/${REPOSITORY}/pulls` && method === 'POST') return createPull(body ?? {});
    const labelled = new RegExp(`^/repos/${REPOSITORY}/issues/(\\d+)/labels(?:/([^/]+))?$`).exec(url.pathname);
    if (labelled && (method === 'POST' || method === 'DELETE')) return labelPull(Number(labelled[1]), method, { add: body?.labels, label: labelled[2] && decodeURIComponent(labelled[2]) });
    const runs = new RegExp(`^/repos/${REPOSITORY}/actions/workflows/([^/]+)/runs$`).exec(url.pathname);
    if (runs) return { body: workflowRuns(decodeURIComponent(runs[1]), Object.fromEntries(url.searchParams)) };
    if (url.pathname === `/repos/${REPOSITORY}/pulls`) {
      const query = Object.fromEntries(url.searchParams);
      const owner = REPOSITORY.split('/')[0];
      if (query.state !== 'open' || query.head !== `${owner}:${RELEASE_BRANCH}` || query.base !== 'main') return { body: [] };
      if (github.pulls !== undefined) return { body: github.pulls };
      const open = [...pulls.values()].map(settle).filter(pull => pull.state === 'open');
      return { body: open.map(pull => pullRequest(pull.head, { number: pull.number, labels: pull.labels })) };
    }
    if (url.pathname === `/repos/${REPOSITORY}/actions/variables/${RELEASE_PLEASE_AUTHOR_VARIABLE}` && github.variable !== undefined) {
      return { body: { name: RELEASE_PLEASE_AUTHOR_VARIABLE, value: github.variable } };
    }
    return { status: 404, body: { message: 'Not Found' } };
  };
  // GitHub's API in memory, for the checks called directly.
  const api = githubApi({
    apiUrl: 'https://api.test',
    fetchImpl: async (url, init = {}) => {
      const request = { method: init.method ?? 'GET', body: init.body === undefined ? undefined : JSON.parse(init.body) };
      const { status = 200, body } = answer(new URL(url), request);
      return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
    },
  });

  // Commits files with message, made as view says.
  const commit = (files, message, view = BY_HAND) => {
    for (const [name, content] of Object.entries(files)) {
      fs.mkdirSync(path.dirname(path.join(work, name)), { recursive: true });
      fs.writeFileSync(path.join(work, name), content);
      git('add', name);
    }
    execFileSync('git', ['-C', work, 'commit', '-q', '-m', message], {
      env: {
        ...env,
        GIT_AUTHOR_NAME: view.author.name,
        GIT_AUTHOR_EMAIL: view.author.email,
        GIT_COMMITTER_NAME: view.committer.name,
        GIT_COMMITTER_EMAIL: view.committer.email,
      },
    });
    const sha = git('rev-parse', 'HEAD');
    if (view.byGitHub) madeByGitHub.add(sha);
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
  const remoteGit = (...args) => gitAt(dir)('--git-dir', remote, ...args);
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
    openPull(PULL_NUMBER, head);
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
  // The requests the scripts run sent to the local server, each {url, method, headers, body}.
  const requests = async () => (server === undefined ? [] : (await server).requests);
  // make release-pr-check's check of the release PR from a clone.
  const prCheck = (repo, args = [], extra = {}) => run(CHECK_CLI, ['--checkout', repo, '--pull-request', ...args], extra);
  return { git, commit, github, api, requests, base, releasePullRequest, push, changeCore, CHANGED, clone, cli, run, prCheck, remote, remoteGit, work };
}
