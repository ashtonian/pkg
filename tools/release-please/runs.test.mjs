import assert from 'node:assert/strict';
import test from 'node:test';
import { fakeApi as api } from './fake-api.mjs';
import { actionsRuns, runPublishes, SELECTED_STEP } from './runs.mjs';

const SHA = 'c'.repeat(40);
const WORKFLOW_PATH = '.github/workflows/release-please.yml';

const done = (name, conclusion, steps) => ({ name, status: 'completed', conclusion, ...(steps && { steps }) });
const running = name => ({ name, status: 'in_progress', conclusion: null });
const run = (status, conclusion = null) => ({ status, conclusion });
const step = (name, conclusion) => ({ name, status: 'completed', conclusion });
// sdk-release once it selected a release, and once it selected none.
const selected = done('sdk-release', 'success', [step('Run tools/release-please/select-publication.mjs', 'success'), step(SELECTED_STEP, 'success')]);
const selectedNone = done('sdk-release', 'success', [step('Run tools/release-please/select-publication.mjs', 'success'), step(SELECTED_STEP, 'skipped')]);
const tagged = [done('release-please', 'success'), done('release-sums', 'success')];

test('a run publishes the release at its commit while it can still select it', () => {
  const cases = [
    { name: 'published', run: run('completed', 'cancelled'), jobs: [...tagged, selected, done('ci / scope', 'success'), done('publish', 'success')], want: { publishes: true, state: 'published it' } },
    { name: 'queued, no job yet', run: run('queued'), jobs: [], want: { publishes: true, state: 'queued' } },
    { name: 'release-please waiting for the group', run: run('in_progress'), jobs: [{ name: 'release-please', status: 'waiting', conclusion: null }], want: { publishes: true, state: 'in progress' } },
    { name: 'sdk-release to come', run: run('in_progress'), jobs: [...tagged], want: { publishes: true, state: 'in progress' } },
    { name: 'sdk-release selecting', run: run('in_progress'), jobs: [...tagged, running('sdk-release')], want: { publishes: true, state: 'in progress' } },
    { name: 'selected, publish to come', run: run('in_progress'), jobs: [...tagged, selected, running('ci / scope')], want: { publishes: true, state: 'in progress' } },
    { name: 'sdk-release failed, run still going', run: run('in_progress'), jobs: [...tagged, done('sdk-release', 'failure'), running('ci / scope')], want: { publishes: true, state: 'in progress' } },
  ];
  for (const tc of cases) assert.deepEqual(runPublishes(tc.run, tc.jobs), tc.want, tc.name);
});

test('a run cancelled, failed before its selection or past it does not publish it', () => {
  const cases = [
    // Cancelled while waiting for release-please-tags: the job lists as completed, cancelled.
    { name: 'release-please cancelled', run: run('completed', 'cancelled'), jobs: [done('release-please', 'cancelled')], want: 'its release-please job concluded cancelled' },
    { name: 'release-please failed, run still going', run: run('in_progress'), jobs: [done('release-please', 'failure'), running('release-sums')], want: 'its release-please job concluded failure' },
    { name: 'release-please skipped', run: run('completed', 'success'), jobs: [done('release-please', 'skipped'), done('sdk-release', 'skipped'), done('ci', 'skipped'), done('publish', 'skipped')], want: 'its release-please job concluded skipped' },
    // ci and publish need release-sums, which fails again on a rerun.
    { name: 'release-sums failed', run: run('completed', 'failure'), jobs: [done('release-please', 'success'), done('release-sums', 'failure'), selected, done('ci', 'skipped'), done('publish', 'skipped')], want: 'its release-sums job failed, which a rerun repeats' },
    { name: 'release-sums failed, run still going', run: run('in_progress'), jobs: [done('release-please', 'success'), done('release-sums', 'failure'), running('sdk-release')], want: 'its release-sums job failed, which a rerun repeats' },
    // sdk-release read the tags before this one existed; the run's later jobs change nothing.
    { name: 'selected nothing', run: run('completed', 'success'), jobs: [...tagged, selectedNone, done('ci / scope', 'success'), done('ci / proxy', 'skipped'), done('publish', 'skipped')], want: 'its sdk-release job selected no release' },
    { name: 'selected nothing, ci still running', run: run('in_progress'), jobs: [...tagged, selectedNone, running('ci / scope')], want: 'its sdk-release job selected no release' },
    { name: 'selected nothing, ci failed', run: run('completed', 'failure'), jobs: [...tagged, selectedNone, done('ci / scope', 'failure'), done('publish', 'skipped')], want: 'its sdk-release job selected no release' },
    { name: 'selected nothing, ci replaced', run: run('completed', 'cancelled'), jobs: [...tagged, selectedNone, done('ci / scope', 'cancelled'), done('publish', 'skipped')], want: 'its sdk-release job selected no release' },
    // A run of a workflow without the step selected nothing it records.
    { name: 'no selection step', run: run('in_progress'), jobs: [...tagged, done('sdk-release', 'success', [step('Run tools/release-please/select-publication.mjs', 'success')])], want: 'its sdk-release job selected no release' },
    // Its release-please job tagged nothing, its sdk-release then failed, and
    // its published job passed: the tag a later run created at its commit is
    // named by no one unless that later run refuses it.
    { name: 'sdk-release failed', run: run('completed', 'failure'), jobs: [...tagged, done('sdk-release', 'failure', [step('Run tools/release-please/select-publication.mjs', 'failure'), step(SELECTED_STEP, 'skipped')]), done('ci / scope', 'success'), done('publish', 'skipped'), done('published', 'success')], want: 'failure without publishing it' },
    { name: 'ci failed', run: run('completed', 'failure'), jobs: [...tagged, selected, done('ci / scope', 'failure'), done('publish', 'skipped')], want: 'failure without publishing it' },
    { name: 'publish failed', run: run('completed', 'failure'), jobs: [...tagged, selected, done('ci / scope', 'success'), done('publish', 'failure')], want: 'failure without publishing it' },
    { name: 'cancelled after its selection', run: run('completed', 'cancelled'), jobs: [...tagged, selected, done('ci / scope', 'cancelled'), done('publish', 'skipped')], want: 'cancelled without publishing it' },
    { name: 'cancelled before any job', run: run('completed', 'cancelled'), jobs: [], want: 'cancelled without publishing it' },
    { name: 'startup failure', run: run('completed', 'startup_failure'), jobs: [], want: 'startup_failure without publishing it' },
  ];
  for (const tc of cases) assert.deepEqual(runPublishes(tc.run, tc.jobs), { publishes: false, state: tc.want }, tc.name);
});

const RUNS = `/repos/owner/repo/actions/workflows/release-please.yml/runs`;
const workflowRun = (id, extra = {}) => ({ id, path: WORKFLOW_PATH, head_sha: SHA, html_url: `https://github.com/owner/repo/actions/runs/${id}`, status: 'completed', conclusion: 'cancelled', ...extra });

test("the lookup reads a commit's push runs of the workflow and each run's latest jobs", async t => {
  const { apiUrl, requests } = await api(t, url => {
    if (url.pathname === RUNS) {
      return { body: { total_count: 4, workflow_runs: [
        workflowRun(1),
        workflowRun(2, { status: 'in_progress', conclusion: null }),
        // Matched by path and commit, never by name, which is the run-name.
        workflowRun(3, { path: '.github/workflows/ci.yml', name: 'release-please' }),
        workflowRun(4, { head_sha: 'd'.repeat(40) }),
      ] } };
    }
    if (url.pathname === '/repos/owner/repo/actions/runs/1/jobs') return { body: { total_count: 1, jobs: [done('release-please', 'cancelled')] } };
    if (url.pathname === '/repos/owner/repo/actions/runs/2/jobs') return { body: { total_count: 0, jobs: [] } };
    return { status: 404, body: {} };
  });
  const runsOf = actionsRuns({ apiUrl, token: 'secret', repository: 'owner/repo', workflow: 'release-please.yml' });
  assert.deepEqual(await runsOf(SHA), [
    { id: 1, url: 'https://github.com/owner/repo/actions/runs/1', publishes: false, state: 'its release-please job concluded cancelled' },
    { id: 2, url: 'https://github.com/owner/repo/actions/runs/2', publishes: true, state: 'in progress' },
  ]);
  const [runs, ...jobs] = requests;
  assert.deepEqual(Object.fromEntries(runs.url.searchParams), { event: 'push', head_sha: SHA, per_page: '100', page: '1' });
  assert.equal(runs.headers.authorization, 'Bearer secret');
  assert.equal(runs.headers.accept, 'application/vnd.github+json');
  assert.equal(runs.headers['x-github-api-version'], '2022-11-28');
  assert.deepEqual(jobs.map(request => [request.url.pathname, request.url.searchParams.get('filter')]).sort(),
    [['/repos/owner/repo/actions/runs/1/jobs', 'latest'], ['/repos/owner/repo/actions/runs/2/jobs', 'latest']]);
});

test('the lookup reads every page, below an API path prefix too', async t => {
  const all = Array.from({ length: 150 }, (_, i) => done(`ci / job-${i}`, 'success'));
  const { apiUrl, requests } = await api(t, url => {
    if (url.pathname === `/api/v3${RUNS}`) return { body: { total_count: 1, workflow_runs: [workflowRun(7, { conclusion: 'success' })] } };
    const page = Number(url.searchParams.get('page'));
    return { body: { total_count: all.length + 2, jobs: page === 1 ? [done('release-please', 'success'), ...all.slice(0, 99)] : [...all.slice(99), selectedNone] } };
  });
  const runsOf = actionsRuns({ apiUrl: `${apiUrl}/api/v3/`, token: 'secret', repository: 'owner/repo', workflow: 'release-please.yml' });
  assert.deepEqual(await runsOf(SHA), [{ id: 7, url: 'https://github.com/owner/repo/actions/runs/7', publishes: false, state: 'its sdk-release job selected no release' }]);
  assert.deepEqual(requests.slice(1).map(request => request.url.searchParams.get('page')), ['1', '2']);
});

// A lookup without a deadline would hang on the unanswered request; the
// test's own timeout fails it instead.
test('the lookup fails on HTTP errors, malformed answers, timeouts and a missing token', { timeout: 10_000 }, async t => {
  const answers = {
    '/403': { status: 403, body: { message: 'Resource not accessible by integration' } },
    '/500': { status: 500, body: {} },
    '/malformed': { body: '{"total_count": 1,' },
    '/no-list': { body: { total_count: 1 } },
    '/hang': 'hang',
  };
  const { apiUrl } = await api(t, url => answers[`/${url.pathname.split('/')[1]}`]);
  const cases = [
    ['403', /^Error: GET .*\/runs\?event=push&head_sha=c+&per_page=100&page=1: HTTP 403$/],
    ['500', /HTTP 500/],
    ['malformed', SyntaxError],
    ['no-list', /no workflow_runs list/],
    ['hang', { name: 'TimeoutError' }],
  ];
  for (const [prefix, want] of cases) {
    const runsOf = actionsRuns({ apiUrl: `${apiUrl}/${prefix}`, token: 'secret', repository: 'owner/repo', workflow: 'release-please.yml', timeoutMs: 200 });
    await assert.rejects(runsOf(SHA), want, prefix);
  }
  const fetchImpl = () => assert.fail('no request without a token');
  await assert.rejects(actionsRuns({ apiUrl, token: '', repository: 'owner/repo', workflow: 'release-please.yml', fetchImpl })(SHA), /^Error: no GITHUB_TOKEN to read the Actions API with$/);
});
