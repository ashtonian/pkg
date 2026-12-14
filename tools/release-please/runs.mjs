// Workflow runs read from GitHub's Actions API: whether a push's run of the
// release-please workflow publishes the Quarry release tagged at its commit,
// and which runs of a workflow have yet to complete. A run's sdk-release job
// selects the release from the tags, so a run whose selection is still to
// come publishes a release another run tagged; one whose release-please or
// release-sums job did not pass, whose sdk-release job selected nothing, or
// that completed without publishing never does (tools/release-please/README.md,
// "Operations").

import { githubApi } from './github-api.mjs';

// The release-please workflow's jobs this reads, by the names the API gives
// them: each job's id, since none sets a name.
export const JOBS = { release: 'release-please', sums: 'release-sums', select: 'sdk-release', publish: 'publish' };

// The step of sdk-release that runs only when it selected a release: the API
// shows a job's steps, not its outputs.
export const SELECTED_STEP = 'Selected a release to publish';

const PER_PAGE = 100;

// runPublishes says whether a run publishes the release at its commit, and
// its state in words. A completed run published it or never will: one that
// failed before selecting the release ran its published job before the tag
// existed, so only the run that tagged it can name it.
export function runPublishes(run, jobs) {
  const named = name => jobs.find(job => job.name === name);
  const done = job => job?.status === 'completed';
  const release = named(JOBS.release);
  const sums = named(JOBS.sums);
  const select = named(JOBS.select);
  const publish = named(JOBS.publish);
  if (publish?.conclusion === 'success') return { publishes: true, state: 'published it' };
  if (done(release) && release.conclusion !== 'success') {
    return { publishes: false, state: `its ${JOBS.release} job concluded ${release.conclusion}` };
  }
  // ci and publish need it, and a rerun checks the same go.work.sum.
  if (done(sums) && sums.conclusion === 'failure') {
    return { publishes: false, state: `its ${JOBS.sums} job failed, which a rerun repeats` };
  }
  // It read the tags before this one existed, and a rerun keeps its outputs.
  if (done(select) && select.conclusion === 'success' && !select.steps?.some(step => step.name === SELECTED_STEP && step.conclusion === 'success')) {
    return { publishes: false, state: `its ${JOBS.select} job selected no release` };
  }
  if (run.status !== 'completed') return { publishes: true, state: run.status.replaceAll('_', ' ') };
  return { publishes: false, state: `${run.conclusion} without publishing it` };
}

// actionsRuns returns the lookup sdk-release asks before refusing a release
// an earlier push brought: commit => each push run of workflow (its file
// name, release-please.yml) on that commit, with whether it publishes. A run
// is matched by the workflow's path, never its name, which is the run-name.
// Any HTTP error, timeout or malformed answer throws, and the caller refuses.
export function actionsRuns({ apiUrl, token, repository, workflow, fetchImpl = fetch, timeoutMs = 30_000 }) {
  const path = workflowPath(workflow);
  const api = githubApi({ apiUrl, token, fetchImpl, timeoutMs });
  const list = (endpoint, params, key) => {
    if (!token) throw new Error('no GITHUB_TOKEN to read the Actions API with');
    return listAll(api, endpoint, params, key);
  };
  return async commit => {
    const endpoint = workflowRunsEndpoint(repository, workflow);
    const runs = (await list(endpoint, { event: 'push', head_sha: commit }, 'workflow_runs')).filter(run => run.path === path && run.head_sha === commit);
    return Promise.all(runs.map(async run => {
      const jobs = await list(`repos/${repository}/actions/runs/${run.id}/jobs`, { filter: 'latest' }, 'jobs');
      return { id: run.id, url: run.html_url, ...runPublishes(run, jobs) };
    }));
  };
}

// Every page of the list endpoint answers under key, read from GitHub (api,
// github-api.mjs) with params as its query, bounded by the total_count its
// first page gives.
async function listAll(api, endpoint, params, key) {
  const items = [];
  for (let page = 1; ; page++) {
    const query = { ...params, per_page: PER_PAGE, page };
    const body = await api.get(endpoint, query);
    if (!Array.isArray(body?.[key]) || !Number.isInteger(body.total_count)) throw new Error(`GET ${api.url(endpoint, query)}: no ${key} list`);
    items.push(...body[key]);
    if (body[key].length < PER_PAGE || items.length >= body.total_count) return items;
  }
}

const workflowRunsEndpoint = (repository, workflow) => `repos/${repository}/actions/workflows/${encodeURIComponent(workflow)}/runs`;
const workflowPath = workflow => `.github/workflows/${workflow}`;

// The statuses of a run that has yet to complete. The runs API filters by
// one status at a time.
const INCOMPLETE_STATUSES = ['requested', 'queued', 'pending', 'waiting', 'in_progress'];

// incompleteRuns lists the runs of workflow (its file name, such as
// release-pr.yml) in repository that have yet to complete, of those params
// select (the runs API's event and branch), read from GitHub (api,
// github-api.mjs). A run is matched by the workflow's path, never its name.
export async function incompleteRuns(api, repository, workflow, params = {}) {
  const endpoint = workflowRunsEndpoint(repository, workflow);
  const runs = [];
  for (const status of INCOMPLETE_STATUSES) {
    const listed = await listAll(api, endpoint, { ...params, status }, 'workflow_runs');
    runs.push(...listed);
  }
  const ofWorkflow = runs.filter(run => run.path === workflowPath(workflow));
  return ofWorkflow;
}
