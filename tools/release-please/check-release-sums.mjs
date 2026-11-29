// Checks the go.mod checksums a release requires in go.work.sum (README.md,
// "go.work.sum"): the release PR's merge before it happens, from make
// release-pr-check, and release commits' after release-please runs, from the
// release-please workflow.
//
//   node tools/release-please/check-release-sums.mjs --pull-request [--build-only] [--repo owner/name] [--remote origin] [--branch main]
//   node tools/release-please/check-release-sums.mjs [--pushed <before>..<after> [--release-shas <json>]] [--release-commit <sha>…]
import { parseArgs } from 'node:util';
import { GITHUB_API_URL, githubApi } from './github-api.mjs';
import { annotation } from './outputs.mjs';
import {
  PushOutsideHistory, checkReleaseBranchBuild, checkReleaseCommit, checkReleasePullRequest, heldSums, parsePushed, parseReleaseShas,
  pushedReleaseCommits, releaseBranchProvenance, releasePleaseAuthor, releasePullRequestVerdict, releaseTag, sumLines,
} from './release-sums.mjs';

const USAGE = 'give --pull-request, or the release commits to check: --pushed <before>..<after>, --release-shas <json>, --release-commit <sha>';
const RELEASE_SHAS_USAGE = '--release-shas lists the commits release-please tagged for a push: give it with --pushed <before>..<after>, or check commits with --release-commit';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      'pull-request': { type: 'boolean', default: false },
      'build-only': { type: 'boolean', default: false },
      repo: { type: 'string', default: process.env.GITHUB_REPOSITORY },
      'release-commit': { type: 'string', multiple: true, default: [] },
      pushed: { type: 'string' },
      'release-shas': { type: 'string' },
      remote: { type: 'string', default: 'origin' },
      branch: { type: 'string', default: 'main' },
      checkout: { type: 'string', default: '.' },
    },
  });
  const releaseCommits = values['release-commit'].length > 0 || values.pushed !== undefined || values['release-shas'] !== undefined;
  if (values['pull-request'] === releaseCommits) throw new Error(USAGE);
  if (values['build-only'] && !values['pull-request']) throw new Error('--build-only checks the release PR: give it with --pull-request');
  if (values['pull-request'] && !/^[^/\s]+\/[^/\s]+$/.test(values.repo ?? '')) throw new Error(`--pull-request reads the release PR's commits from GitHub: give --repo owner/name, or set GITHUB_REPOSITORY (got ${JSON.stringify(values.repo)})`);
  if (values.pushed !== undefined) values.pushed = parsePushed(values.pushed);
  const tagged = values['release-shas'];
  values['release-shas'] = parseReleaseShas(tagged);
  // release_shas is a push's release-please output; it comes with the push.
  if (tagged !== undefined && values.pushed === undefined) throw new Error(RELEASE_SHAS_USAGE);
  return values;
}

async function main() {
  const args = parseOptions();
  const fail = (text, title = 'go.work.sum') => {
    console.log(annotation('error', title, text));
    process.exitCode = 1;
  };

  if (args['pull-request']) {
    // release-please names the one release PR of a manifest by its target
    // branch; only this check needs release-please itself.
    const { BranchName } = await import('release-please/build/src/util/branch-name.js');
    const releaseBranch = BranchName.ofTargetBranch(args.branch).toString();
    const api = githubApi({ apiUrl: process.env.GITHUB_API_URL || GITHUB_API_URL, token: process.env.GITHUB_TOKEN });
    const author = await releasePleaseAuthor(api, args.repo, process.env);
    const options = {
      remote: args.remote,
      branch: args.branch,
      releaseBranch,
      provenance: commits => releaseBranchProvenance(api, args.repo, commits, author),
    };
    const check = args['build-only'] ? checkReleaseBranchBuild : checkReleasePullRequest;
    const verdict = releasePullRequestVerdict(await check(args.checkout, options), { ...options, buildOnly: args['build-only'] });
    if (verdict.ok) console.log(verdict.text);
    else fail(verdict.text, 'release PR');
    return;
  }

  const pushed = args.pushed === undefined ? [] : pushedCommits(args);
  const results = [];
  for (const commit of [...pushed, ...args['release-shas'], ...args['release-commit']]) {
    const result = await checkReleaseCommit(args.checkout, commit);
    if (!results.some(seen => seen.commit === result.commit)) results.push(result);
  }
  if (results.length === 0) {
    console.log(`go.work.sum: the push ${args.pushed.before}..${args.pushed.after} changed no version in .release-please-manifest.json, and release-please tagged no commit; nothing to check`);
  }
  for (const result of results) {
    if (result.releases.length === 0) {
      const tags = result.carried.map(releaseTag).join(', ');
      console.log(`go.work.sum: ${result.commit} releases nothing: ${tags === '' ? 'its manifest changes no version' : `the versions its manifest changes are tagged on commits it merges (${tags})`}`);
    } else if (result.add.length > 0 || result.remove.length > 0) {
      fail(`go.work.sum at ${result.commit} does not hold the go.mod checksums its release requires. Commit the change to ${args.branch}'s go.work.sum; the tags stand:\n${sumLines(result)}`);
    } else {
      console.log(`go.work.sum at ${result.commit} holds ${heldSums(result)}`);
    }
  }
}

function pushedCommits(args) {
  try {
    return pushedReleaseCommits(args.checkout, { remote: args.remote, ...args.pushed });
  } catch (err) {
    if (err instanceof PushOutsideHistory) throw new Error(`${err.message}; check each release commit with --release-commit`);
    throw err;
  }
}

main().catch(err => {
  console.error(`check-release-sums failed: ${err.message ?? err}`);
  process.exitCode = 2;
});
