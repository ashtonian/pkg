import assert from 'node:assert/strict';
import { execFileSync, spawn, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { fakeApi } from './fake-api.mjs';
import { checkPublished, earlierPublication, earlierRefusal, publication, refusal, releaseTagsByCommit, remoteReleaseTags, unpublishedEarlier } from './publication.mjs';

const CLI = fileURLToPath(new URL('select-publication.mjs', import.meta.url));
const PUBLISHED = fileURLToPath(new URL('check-published.mjs', import.meta.url));
const REPOSITORY = 'owner/repo';
const done = (name, conclusion) => ({ name, status: 'completed', conclusion });
// No release the run's release-please job tagged outside the push.
const NONE = { earlier: [], later: [] };
const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_SYSTEM: '/dev/null', GITHUB_ACTIONS: '', GITHUB_OUTPUT: '', GITHUB_REPOSITORY: '', GITHUB_API_URL: '', GITHUB_TOKEN: '' };

// main with a remote: each release commit changes the manifest and is tagged
// as release-please tags it, <path>/v<version>, and a push is the range of
// main's commits from one commit to another.
function scratch(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'publication-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const gitAt = repo => (...args) => execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.com', ...args], { encoding: 'utf8', env }).trim();
  const work = path.join(dir, 'work');
  fs.mkdirSync(work);
  const git = gitAt(work);
  git('init', '-q', '-b', 'main');
  let versions = { quarry: '0.1.0', core: '0.1.0' };
  const commit = (message, files = {}) => {
    for (const [name, content] of Object.entries(files)) {
      fs.writeFileSync(path.join(work, name), content);
      git('add', name);
    }
    git('commit', '-q', '--allow-empty', '-m', message);
    return git('rev-parse', 'HEAD');
  };
  // A release commit of the versions given, tagged as release-please tags it.
  const release = (released, { tag = true } = {}) => {
    versions = { ...versions, ...released };
    const sha = commit('chore: release main', { '.release-please-manifest.json': `${JSON.stringify(versions)}\n` });
    if (tag) for (const [where, version] of Object.entries(released)) git('tag', `${where}/v${version}`, sha);
    return sha;
  };
  const base = commit('feat: first', { '.release-please-manifest.json': `${JSON.stringify(versions)}\n` });
  const remote = path.join(dir, 'remote.git');
  gitAt(dir)('init', '-q', '--bare', '-b', 'main', remote);
  git('remote', 'add', 'origin', remote);
  const push = () => {
    git('push', '-q', 'origin', 'main', '--tags');
    return git('rev-parse', 'HEAD');
  };
  const clone = (...flags) => {
    const into = fs.mkdtempSync(path.join(dir, 'clone-'));
    gitAt(dir)('clone', '-q', ...flags, `file://${remote}`, into);
    return into;
  };
  // Asynchronous, so a fake API in this process answers the command.
  const cli = async (repo, args, extraEnv = {}, script = CLI) => {
    const output = path.join(dir, `output-${Math.random().toString(36).slice(2)}`);
    fs.writeFileSync(output, '');
    const child = spawn('node', [script, '--checkout', repo, ...args], { env: { ...env, GITHUB_OUTPUT: output, GITHUB_REPOSITORY: REPOSITORY, ...extraEnv } });
    let stdout = '';
    let stderr = '';
    child.stdout.setEncoding('utf8').on('data', chunk => { stdout += chunk; });
    child.stderr.setEncoding('utf8').on('data', chunk => { stderr += chunk; });
    const status = await new Promise((resolve, reject) => child.on('error', reject).on('close', resolve));
    return { status, stdout, stderr, outputs: readOutputs(fs.readFileSync(output, 'utf8')) };
  };
  return { git, work, base, commit, release, push, clone, cli };
}

// The step outputs a GITHUB_OUTPUT file holds, as the runner reads them.
function readOutputs(text) {
  const outputs = {};
  const lines = text.split('\n');
  for (let i = 0; i < lines.length; i++) {
    const match = /^([^<]+)<<(.+)$/.exec(lines[i]);
    if (!match) continue;
    const end = lines.indexOf(match[2], i + 1);
    outputs[match[1]] = lines.slice(i + 1, end).join('\n');
    i = end;
  }
  return outputs;
}

test("a push's run publishes the release tagged at its head", t => {
  const { work, base, release } = scratch(t);
  const head = release({ quarry: '0.2.0', core: '0.2.0' });
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: head }), { head, tag: 'quarry/v0.2.0', refused: [], ...NONE });
});

test('two release commits pushed together publish the head\'s and refuse the earlier one', t => {
  const { work, base, release } = scratch(t);
  const first = release({ quarry: '0.2.0' });
  const head = release({ quarry: '0.3.0' });
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: head }), { head, tag: 'quarry/v0.3.0', refused: [{ tag: 'quarry/v0.2.0', commit: first }], ...NONE });
});

test('a release commit pushed with a later commit has no run of its own and is refused', t => {
  const { work, base, release, commit } = scratch(t);
  const tagged = release({ quarry: '0.2.0' });
  const head = commit('feat(quarry): next');
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: head }), { head, tag: '', refused: [{ tag: 'quarry/v0.2.0', commit: tagged }], ...NONE });
  // Its own push's run publishes it; the later push's has nothing.
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: tagged }), { head: tagged, tag: 'quarry/v0.2.0', refused: [], ...NONE });
  assert.deepEqual(publication(work, { path: 'quarry', before: tagged, after: head }), { head, tag: '', refused: [], ...NONE });
});

test('releases of other paths, and of paths below it, are not the path\'s', t => {
  const { git, work, base, release } = scratch(t);
  const core = release({ core: '0.2.0' });
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: core }), { head: core, tag: '', refused: [], ...NONE });
  git('tag', 'quarry/sdk/v1.0.0', core);
  git('tag', 'quarry/validate/v1.0.0', core);
  git('tag', 'quarry/v1.0', core);
  git('tag', 'quarry/v1.0.0-rc.1x/y', core);
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: core }).tag, '');
  assert.deepEqual([...releaseTagsByCommit(work, 'quarry/sdk')], [[core, ['quarry/sdk/v1.0.0']]]);
});

test('an annotated tag counts at the commit it names', t => {
  const { git, work, base, release } = scratch(t);
  const head = release({ quarry: '0.2.0' }, { tag: false });
  git('tag', '-a', '-m', 'release', 'quarry/v0.2.0', head);
  assert.equal(publication(work, { path: 'quarry', before: base, after: head }).tag, 'quarry/v0.2.0');
});

test('a pre-release is refused as stable-only, at the head, in the push and before it', t => {
  const { git, work, base, release, commit } = scratch(t);
  const first = release({ quarry: '0.2.0-rc.1' });
  const earlier = release({ quarry: '0.2.0-rc.2' }, { tag: false });
  git('tag', '-a', '-m', 'release', 'quarry/v0.2.0-rc.2', earlier);
  const head = release({ quarry: '0.2.0-rc.3' });
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: head }), {
    head, tag: '', refused: [{ tag: 'quarry/v0.2.0-rc.1', commit: first }, { tag: 'quarry/v0.2.0-rc.2', commit: earlier }, { tag: 'quarry/v0.2.0-rc.3', commit: head }], ...NONE,
  });
  // One this run tagged before the push asks no run: none publishes a pre-release.
  const later = commit('feat(quarry): next');
  assert.deepEqual(publication(work, { path: 'quarry', before: head, after: later, tagged: [earlier] }), {
    head: later, tag: '', refused: [{ tag: 'quarry/v0.2.0-rc.2', commit: earlier }], ...NONE,
  });
  assert.equal(refusal({ tag: 'quarry/v0.2.0-rc.3', commit: head }, { path: 'quarry', repository: REPOSITORY, head }),
    `quarry/v0.2.0-rc.3 is not published: publication is stable-only, and quarry/v0.2.0-rc.3 at ${head} is a pre-release. Delete its tag and GitHub release, or release a stable version`);
});

test('a release commit tagged twice for one path is refused outright', t => {
  const { git, work, base, release } = scratch(t);
  const head = release({ quarry: '0.2.0' });
  git('tag', 'quarry/v0.2.1', head);
  assert.throws(() => publication(work, { path: 'quarry', before: base, after: head }), new RegExp(`^Error: ${head} is tagged quarry/v0\\.2\\.0 and quarry/v0\\.2\\.1: a release commit releases one version of quarry$`));
});

test('the refusal names the runs that check and publish the release from its tag', () => {
  const at = { tag: 'quarry/v0.2.0', commit: 'a'.repeat(40) };
  const head = 'b'.repeat(40);
  const checks = `Publish it with gh workflow run release-please.yml -R ${REPOSITORY} --ref quarry/v0.2.0 -f tag=quarry/v0.2.0 -f publish=true, which runs the SDK checks at the tag before it publishes`;
  assert.equal(
    refusal(at, { path: 'quarry', repository: REPOSITORY, head }),
    `quarry/v0.2.0 is not published: npm provenance attests a run's own commit, and this push brought ${at.commit} before its head ${head}, so no run publishes it. ${checks}`,
  );
});

// A push's run tagged a release an earlier push brought: that push's run
// was cancelled before its release-please job ran, so this one's tagged it.
function earlierRelease(t) {
  const repo = scratch(t);
  const { base, release, commit, push, git } = repo;
  push();
  const earlier = release({ quarry: '0.2.0' }, { tag: false });
  push();
  const head = commit('feat(quarry): next');
  git('tag', 'quarry/v0.2.0', earlier);
  push();
  return { ...repo, base, earlier, head };
}

test("a release the run tagged at a commit before the push is earlier's; one after it, later's", t => {
  const { work, base, release, git, earlier, head } = earlierRelease(t);
  const core = release({ core: '0.2.0' });
  const after = release({ quarry: '0.3.0' });
  git('checkout', '-q', head);
  // The run's tagged commits: the earlier release, the head, one with no
  // quarry release, and one after the head (release-please tags main as it is).
  const tagged = [earlier, head, earlier, core, after];
  assert.deepEqual(publication(work, { path: 'quarry', before: earlier, after: head, tagged }), {
    head, tag: '', refused: [], earlier: [{ tag: 'quarry/v0.2.0', commit: earlier }], later: [{ tag: 'quarry/v0.3.0', commit: after }],
  });
  // A release the push brought is the push's own: refused, neither earlier nor later.
  assert.deepEqual(publication(work, { path: 'quarry', before: base, after: head, tagged }), {
    head, tag: '', refused: [{ tag: 'quarry/v0.2.0', commit: earlier }], earlier: [], later: [{ tag: 'quarry/v0.3.0', commit: after }],
  });
});

test("an earlier release is refused unless a run on its commit publishes it, and when its runs can't be read", async () => {
  const at = { tag: 'quarry/v0.2.0', commit: 'a'.repeat(40) };
  const lookups = {
    publishing: async () => [{ id: 1, publishes: false, state: 'its release-please job concluded cancelled' }, { id: 2, publishes: true, state: 'in progress' }],
    none: async () => [],
    cancelled: async () => [{ id: 1, publishes: false, state: 'its release-please job concluded cancelled' }, { id: 3, publishes: false, state: 'cancelled without publishing it' }],
    unreadable: async () => { throw new Error('GET https://api.github.com/x: HTTP 403'); },
  };
  const settled = {};
  for (const [name, runsOf] of Object.entries(lookups)) [settled[name]] = await earlierPublication([at], runsOf);
  assert.deepEqual(unpublishedEarlier(Object.values(settled)), [settled.none, settled.cancelled, settled.unreadable]);

  const checks = `Publish it with gh workflow run release-please.yml -R ${REPOSITORY} --ref quarry/v0.2.0 -f tag=quarry/v0.2.0 -f publish=true, which runs the SDK checks at the tag before it publishes`;
  const opening = `quarry/v0.2.0 is not published: this run's release-please job tagged it at ${at.commit}, which an earlier push brought, and`;
  const words = name => earlierRefusal(settled[name], { repository: REPOSITORY, workflow: 'release-please.yml' });
  assert.equal(words('none'), `${opening} it has no push run of release-please.yml. ${checks}`);
  assert.equal(words('cancelled'), `${opening} no push run of release-please.yml on it publishes it (run 1: its release-please job concluded cancelled; run 3: cancelled without publishing it). ${checks}`);
  assert.equal(words('unreadable'), `${opening} its runs of release-please.yml could not be read (GET https://api.github.com/x: HTTP 403), so none is known to publish it. ${checks}`);
});

test("the command refuses an earlier release by its commit's runs, read from the Actions API", async t => {
  const { earlier, head, clone, cli } = earlierRelease(t);
  const repo = clone();
  const jobs = { 1: [done('release-please', 'cancelled')], 2: [{ name: 'release-please', status: 'waiting', conclusion: null }] };
  let runs = [];
  const { apiUrl, requests } = await fakeApi(t, url => {
    if (url.pathname === `/repos/${REPOSITORY}/actions/workflows/release-please.yml/runs` && url.searchParams.get('head_sha') === earlier) {
      return { body: { total_count: runs.length, workflow_runs: runs } };
    }
    const job = /^\/repos\/owner\/repo\/actions\/runs\/(\d+)\/jobs$/.exec(url.pathname);
    if (job) return { body: { total_count: jobs[job[1]].length, jobs: jobs[job[1]] } };
    return { status: 500, body: {} };
  });
  const select = extraEnv => cli(repo, ['--path', 'quarry', '--pushed', `${earlier}..${head}`, '--release-shas', JSON.stringify([earlier]), '--workflow', 'release-please.yml'],
    { GITHUB_API_URL: apiUrl, GITHUB_TOKEN: 'secret', ...extraEnv });
  const workflowRun = (id, status, conclusion) => ({ id, path: '.github/workflows/release-please.yml', head_sha: earlier, status, conclusion, html_url: `https://github.com/${REPOSITORY}/actions/runs/${id}` });

  runs = [workflowRun(1, 'completed', 'cancelled')];
  let run = await select();
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.outputs.tag, '');
  assert.equal(run.outputs.refusals, earlierRefusal(
    { tag: 'quarry/v0.2.0', commit: earlier, runs: [{ id: 1, publishes: false, state: 'its release-please job concluded cancelled' }] },
    { repository: REPOSITORY, workflow: 'release-please.yml' }));
  assert.equal(run.stdout, `quarry: no release is tagged at ${head}; nothing to publish\n`
    + `quarry: quarry/v0.2.0, tagged by this run at ${earlier} before the push, has no run that publishes it; unpublished fails naming it\n`);
  assert.equal(requests[0].headers.authorization, 'Bearer secret');

  // Its own run waits for release-please-tags: it selects and publishes the release.
  runs = [workflowRun(1, 'completed', 'cancelled'), workflowRun(2, 'in_progress', null)];
  run = await select();
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.deepEqual(run.outputs, { tag: '', refusals: '' });
  assert.match(run.stdout, new RegExp(`quarry/v0\\.2\\.0, tagged by this run at ${earlier} before the push, is run 2's to publish \\(in progress\\)\n$`));

  // An API that can't be read refuses it.
  run = await select({ GITHUB_TOKEN: '' });
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.match(run.outputs.refusals, /its runs of release-please\.yml could not be read \(no GITHUB_TOKEN to read the Actions API with\), so none is known to publish it/);
  run = await select({ GITHUB_API_URL: `${apiUrl}/elsewhere` });
  assert.match(run.outputs.refusals, /could not be read \(GET http:\/\/127\.0\.0\.1:\d+\/elsewhere\/repos\/owner\/repo\/actions\/workflows\/release-please\.yml\/runs\?event=push&head_sha=[0-9a-f]{40}&per_page=100&page=1: HTTP 500\)/);
});

test("the command asks nothing of the Actions API for releases at or after the push's head", async t => {
  const { release, push, clone, cli } = scratch(t);
  const before = push();
  const head = release({ quarry: '0.2.0' });
  push();
  const after = release({ quarry: '0.3.0' });
  push();
  const { apiUrl, requests } = await fakeApi(t, () => ({ status: 500, body: {} }));
  const run = await cli(clone(), ['--path', 'quarry', '--pushed', `${before}..${head}`, '--release-shas', JSON.stringify([head, after]), '--workflow', 'release-please.yml'],
    { GITHUB_API_URL: apiUrl, GITHUB_TOKEN: 'secret' });
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.deepEqual(run.outputs, { tag: 'quarry/v0.2.0', refusals: '' });
  assert.equal(run.stdout, `quarry: ${head} is tagged quarry/v0.2.0; publish follows the push's ci\n`
    + `quarry: quarry/v0.3.0, tagged by this run at ${after} after the push's head, is its own push's run's to publish\n`);
  assert.deepEqual(requests, []);
});

test('the command writes the selection as step outputs, from a shallow clone too', async t => {
  const { base, commit, release, push, clone, cli } = scratch(t);
  push();
  const first = release({ quarry: '0.2.0' });
  const head = release({ quarry: '0.3.0' });
  push();
  const run = await cli(clone('--depth=1', '--no-tags'), ['--path', 'quarry', '--pushed', `${base}..${head}`]);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.outputs.tag, 'quarry/v0.3.0');
  assert.equal(run.outputs.refusals, refusal({ tag: 'quarry/v0.2.0', commit: first }, { path: 'quarry', repository: REPOSITORY, head }));
  assert.equal(run.stdout, `quarry: ${head} is tagged quarry/v0.3.0; publish follows the push's ci\n`
    + `quarry: quarry/v0.2.0, tagged at ${first} before the push's head, has no run of its own; unpublished fails naming it\n`);

  const later = commit('feat(quarry): next');
  push();
  const none = await cli(clone(), ['--path', 'quarry', '--pushed', `${head}..${later}`]);
  assert.equal(none.status, 0, none.stdout + none.stderr);
  assert.deepEqual(none.outputs, { tag: '', refusals: '' });
  assert.equal(none.stdout, `quarry: no release is tagged at ${later}; nothing to publish\n`);
});

test('the command refuses incomplete arguments and a push outside the history', async t => {
  const { base, push, clone, cli } = scratch(t);
  push();
  const repo = clone();
  const cases = [
    [['--pushed', `${base}..${base}`], /^select-publication failed: give --path <release path> and --pushed <before>\.\.<after>\n$/],
    [['--path', 'quarry'], /give --path <release path> and --pushed/],
    [['--path', 'quarry', '--pushed', 'a..--output=x'], /--pushed takes <before>\.\.<after>/],
    [['--path', 'quarry', '--pushed', `${'0'.repeat(40)}..${base}`], new RegExp(`^select-publication failed: the push's before commit ${'0'.repeat(40)} is not in the history; publish each quarry release the push brought from its tag`)],
    [['--path', 'quarry', '--pushed', `${base}..${base}`, '--release-shas', '[]'], /^select-publication failed: give --release-shas <json> with --workflow <file>, the workflow whose runs publish the releases it tagged\n$/],
    [['--path', 'quarry', '--pushed', `${base}..${base}`, '--workflow', 'release-please.yml'], /give --release-shas <json> with --workflow <file>/],
    [['--path', 'quarry', '--pushed', `${base}..${base}`, '--release-shas', '[]', '--workflow', '.github/workflows/release-please.yml'], /--workflow takes a workflow's file name, such as release-please\.yml, not "\.github\/workflows\/release-please\.yml"/],
    [['--path', 'quarry', '--pushed', `${base}..${base}`, '--release-shas', '["abc"]', '--workflow', 'release-please.yml'], /--release-shas takes a JSON array of commit SHAs, not "\[\\"abc\\"\]"/],
  ];
  for (const [args, message] of cases) {
    const run = await cli(repo, args);
    assert.equal(run.status, 2, args.join(' '));
    assert.match(run.stderr, message, args.join(' '));
    assert.deepEqual(run.outputs, {}, args.join(' '));
  }
  const unnamed = spawnSync('node', [CLI, '--checkout', repo, '--path', 'quarry', '--pushed', `${base}..${base}`], { encoding: 'utf8', env });
  assert.equal(unnamed.status, 2);
  assert.match(unnamed.stderr, /give --repo owner\/name, or run under GitHub Actions/);
});

test("the remote's release tags are read as it has them now, an annotated one at the commit it names", t => {
  const { git, release, push, clone } = scratch(t);
  const first = release({ quarry: '0.2.0', core: '0.2.0' });
  push();
  const repo = clone('--depth=1', '--no-tags');
  const second = release({ quarry: '0.3.0' }, { tag: false });
  git('tag', '-a', '-m', 'release', 'quarry/v0.3.0', second);
  git('tag', 'quarry/sdk/v1.0.0', second);
  push();
  // The clone holds no tag; the remote holds both releases, and others' tags beside them.
  assert.deepEqual([...releaseTagsByCommit(repo, 'quarry')], []);
  assert.deepEqual(new Map(remoteReleaseTags(repo, { path: 'quarry' })), new Map([[first, ['quarry/v0.2.0']], [second, ['quarry/v0.3.0']]]));
  assert.deepEqual([...remoteReleaseTags(repo, { path: 'quarry/sdk' })], [[second, ['quarry/sdk/v1.0.0']]]);
});

test("a push's release is published by its own publish job or on the registry already, and otherwise names its dispatch", async () => {
  const commit = 'a'.repeat(40);
  const tags = new Map([[commit, ['quarry/v0.2.0']], ['b'.repeat(40), ['quarry/v0.3.0-rc.1']], ['d'.repeat(40), ['quarry/v0.4.0', 'quarry/v0.4.1']]]);
  const dispatch = `Publish it with gh workflow run release-please.yml -R ${REPOSITORY} --ref quarry/v0.2.0 -f tag=quarry/v0.2.0 -f publish=true, which runs the SDK checks at the tag before it publishes`;
  const asked = [];
  const registry = held => async version => {
    asked.push(version);
    if (held instanceof Error) throw held;
    return held;
  };
  const check = overrides => checkPublished({ path: 'quarry', commit, tags, publishResult: 'skipped', hasVersion: registry(false), repository: REPOSITORY, ...overrides });

  assert.deepEqual(await check({ commit: 'c'.repeat(40) }), { tag: '', ok: true, message: `quarry: no release is tagged at ${'c'.repeat(40)}; nothing to publish` });
  assert.deepEqual(await check({ publishResult: 'success' }), { tag: 'quarry/v0.2.0', ok: true, message: `quarry: quarry/v0.2.0 at ${commit} is published by this run` });
  assert.deepEqual(asked, []);
  assert.deepEqual(await check({ hasVersion: registry(true) }), { tag: 'quarry/v0.2.0', ok: true, message: `quarry: quarry/v0.2.0 at ${commit} is on the registry (this run's publish job was skipped)` });
  assert.deepEqual(asked, ['0.2.0']);
  const outcomes = { skipped: 'was skipped', failure: 'failed', cancelled: 'was cancelled', '': 'did not run' };
  for (const [publishResult, words] of Object.entries(outcomes)) {
    assert.deepEqual(await check({ publishResult }), { tag: 'quarry/v0.2.0', ok: false, message: `quarry/v0.2.0 at ${commit} is not published: this run's publish job ${words}. ${dispatch}` }, publishResult);
  }
  assert.deepEqual(await check({ hasVersion: registry(new Error('registry returned HTTP 500 for https://registry.npmjs.org/x')) }), {
    tag: 'quarry/v0.2.0', ok: false,
    message: `quarry/v0.2.0 at ${commit} is not known to be published: this run's publish job was skipped, and the registry could not be read (registry returned HTTP 500 for https://registry.npmjs.org/x). ${dispatch}`,
  });
  // A pre-release is never published, whatever the registry holds.
  asked.length = 0;
  assert.deepEqual(await check({ commit: 'b'.repeat(40), hasVersion: registry(true) }), {
    tag: 'quarry/v0.3.0-rc.1', ok: false, message: refusal({ tag: 'quarry/v0.3.0-rc.1', commit: 'b'.repeat(40) }, { path: 'quarry', repository: REPOSITORY, head: 'b'.repeat(40) }),
  });
  assert.deepEqual(asked, []);
  await assert.rejects(check({ commit: 'd'.repeat(40) }), /is tagged quarry\/v0\.4\.0 and quarry\/v0\.4\.1: a release commit releases one version of quarry$/);
});

test('the published check reads the tags from the remote and the version from the registry', async t => {
  const { release, push, clone, cli } = scratch(t);
  const before = push();
  // Cloned before the release was tagged, as a run that selected nothing.
  const repo = clone('--depth=1');
  const head = release({ quarry: '0.2.0' });
  push();
  let held = false;
  const { apiUrl: registry, requests } = await fakeApi(t, url => {
    if (url.pathname !== '/%40ashtonian%2Fquarry/0.2.0') return { status: 500, body: {} };
    return held ? { body: { name: '@ashtonian/quarry', version: '0.2.0' } } : { status: 404, body: {} };
  });
  const check = (commit, result, extraEnv) => cli(repo, ['--path', 'quarry', '--package', '@ashtonian/quarry', '--commit', commit, '--publish-result', result, '--registry', `${registry}/`], extraEnv, PUBLISHED);
  const dispatch = `Publish it with gh workflow run release-please.yml -R ${REPOSITORY} --ref quarry/v0.2.0 -f tag=quarry/v0.2.0 -f publish=true, which runs the SDK checks at the tag before it publishes`;

  let run = await check(head, 'skipped');
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.equal(run.stdout, `error: quarry/v0.2.0 at ${head} is not published: this run's publish job was skipped. ${dispatch}\n`);
  run = await check(head, 'skipped', { GITHUB_ACTIONS: 'true' });
  assert.equal(run.stdout, `::error title=Quarry release not published::quarry/v0.2.0 at ${head} is not published: this run's publish job was skipped. ${dispatch}\n`);
  held = true;
  run = await check(head, 'skipped');
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, `quarry: quarry/v0.2.0 at ${head} is on the registry (this run's publish job was skipped)\n`);
  const asked = requests.length;
  for (const [commit, result, stdout] of [[head, 'success', `quarry: quarry/v0.2.0 at ${head} is published by this run\n`], [before, '', `quarry: no release is tagged at ${before}; nothing to publish\n`]]) {
    run = await check(commit, result);
    assert.equal(run.status, 0, run.stdout + run.stderr);
    assert.equal(run.stdout, stdout);
  }
  assert.equal(requests.length, asked);

  const cases = [
    [['--path', 'quarry', '--commit', head, '--publish-result', 'success'], /^check-published failed: give --path <release path>, --package <npm package>, --commit <sha> and --publish-result <the publish job's result>\n$/],
    [['--path', 'quarry', '--package', '@ashtonian/quarry', '--commit', 'HEAD', '--publish-result', 'success'], /--commit takes a full commit SHA, not "HEAD"/],
    [['--path', 'quarry', '--package', '@ashtonian/quarry', '--commit', head, '--publish-result', 'neutral'], /--publish-result takes success, failure, cancelled, skipped or empty, not "neutral"/],
  ];
  for (const [args, message] of cases) {
    run = await cli(repo, args, {}, PUBLISHED);
    assert.equal(run.status, 2, args.join(' '));
    assert.match(run.stderr, message, args.join(' '));
  }
});

// The sdk-release job installs no dependency: the command runs from the
// tool's files with Node.js and git alone.
test('the selection needs no installed dependency', t => {
  const { work, base, release } = scratch(t);
  const head = release({ quarry: '0.2.0' });
  const tool = fs.mkdtempSync(path.join(os.tmpdir(), 'publication-tool-'));
  t.after(() => fs.rmSync(tool, { recursive: true, force: true }));
  const here = path.dirname(CLI);
  for (const file of fs.readdirSync(here)) {
    if (file.endsWith('.mjs') && !file.endsWith('.test.mjs')) fs.copyFileSync(path.join(here, file), path.join(tool, file));
  }
  const run = spawnSync('node', [path.join(tool, 'select-publication.mjs'), '--checkout', work, '--repo', REPOSITORY, '--path', 'quarry', '--pushed', `${base}..${head}`], { encoding: 'utf8', env });
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, `quarry: ${head} is tagged quarry/v0.2.0; publish follows the push's ci\n`);
});
