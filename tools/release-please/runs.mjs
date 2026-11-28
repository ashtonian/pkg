// Whether a push's run of the release-please workflow publishes the Parse
// release tagged at its commit, read from GitHub's Actions API. A run's
// sdk-release job selects the release from the tags, so a run whose
// release-please job has yet to finish, or whose later jobs are still to
// come, publishes a release another run tagged; one cancelled, or whose
// release-please job did not succeed, never does (CONTRIBUTING.md, "Parse
// SDK publication").

// The release-please workflow's jobs this reads, by the names the API gives
// them: each job's id, since none sets a name, and `<caller> / <job>` for the
// jobs of the workflow ci calls.
export const JOBS = { release: 'release-please', select: 'sdk-release', ci: 'ci', publish: 'publish' };

const PER_PAGE = 100;

// runPublishes says whether a run publishes the release at its commit, and
// its state in words. A run that failed once its release-please job had
// succeeded fails on its own, and rerunning its failed jobs selects and
// publishes the release, so it counts as publishing.
export function runPublishes(run, jobs) {
  const named = name => jobs.find(job => job.name === name);
  const release = named(JOBS.release);
  const publish = named(JOBS.publish);
  if (publish?.conclusion === 'success') return { publishes: true, state: 'published it' };
  if (release?.status === 'completed' && release.conclusion !== 'success') {
    return { publishes: false, state: `its ${JOBS.release} job concluded ${release.conclusion}` };
  }
  // ci needs sdk-release; publish skipped after ci passed means sdk-release
  // selected no release: it read the tags before the tag existed.
  const ci = jobs.filter(job => job.name.startsWith(`${JOBS.ci} / `));
  const ciPassed = ci.length > 0 && ci.every(job => job.status === 'completed' && ['success', 'skipped'].includes(job.conclusion));
  if (publish?.conclusion === 'skipped' && ciPassed) {
    return { publishes: false, state: `its ${JOBS.select} job selected no release` };
  }
  if (run.status !== 'completed') return { publishes: true, state: run.status.replaceAll('_', ' ') };
  if (run.conclusion === 'failure') {
    return { publishes: true, state: `failed after its ${JOBS.release} job; rerunning its failed jobs publishes it` };
  }
  return { publishes: false, state: `${run.conclusion} without publishing it` };
}

// actionsRuns returns the lookup sdk-release asks before refusing a release
// an earlier push brought: commit => each push run of workflow (its file
// name, release-please.yml) on that commit, with whether it publishes. A run
// is matched by the workflow's path, never its name, which is the run-name.
// Any HTTP error, timeout or malformed answer throws, and the caller refuses.
export function actionsRuns({ apiUrl, token, repository, workflow, fetchImpl = fetch, timeoutMs = 30_000 }) {
  const path = `.github/workflows/${workflow}`;
  const get = async url => {
    if (!token) throw new Error('no GITHUB_TOKEN to read the Actions API with');
    const response = await fetchImpl(url, {
      headers: {
        Accept: 'application/vnd.github+json',
        Authorization: `Bearer ${token}`,
        'X-GitHub-Api-Version': '2022-11-28',
        'User-Agent': 'release-please-tools',
      },
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (!response.ok) {
      await response.body?.cancel();
      throw new Error(`GET ${url}: HTTP ${response.status}`);
    }
    return response.json();
  };
  // Every page of a list endpoint, bounded by the total_count its first page gives.
  const list = async (endpoint, key) => {
    const items = [];
    for (let page = 1; ; page++) {
      const url = new URL(endpoint, apiUrl.endsWith('/') ? apiUrl : `${apiUrl}/`);
      url.searchParams.set('per_page', PER_PAGE);
      url.searchParams.set('page', page);
      const body = await get(url.href);
      if (!Array.isArray(body?.[key]) || !Number.isInteger(body.total_count)) throw new Error(`GET ${url.href}: no ${key} list`);
      items.push(...body[key]);
      if (body[key].length < PER_PAGE || items.length >= body.total_count) return items;
    }
  };
  return async commit => {
    const endpoint = `repos/${repository}/actions/workflows/${encodeURIComponent(workflow)}/runs?event=push&head_sha=${commit}`;
    const runs = (await list(endpoint, 'workflow_runs')).filter(run => run.path === path && run.head_sha === commit);
    return Promise.all(runs.map(async run => {
      const jobs = await list(`repos/${repository}/actions/runs/${run.id}/jobs?filter=latest`, 'jobs');
      return { id: run.id, url: run.html_url, ...runPublishes(run, jobs) };
    }));
  };
}
