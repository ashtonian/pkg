// Checks the go.mod checksums a release requires in go.work.sum (README.md,
// "go.work.sum"): the release PR's merge before it happens, from make
// release-pr-check, and release commits' after release-please runs, from the
// release-please workflow.
//
//   node tools/release-please/check-release-sums.mjs --pull-request [--remote origin] [--branch main]
//   node tools/release-please/check-release-sums.mjs [--pushed <before>..<after> [--release-shas <json>]] [--release-commit <sha>…]
import { parseArgs } from 'node:util';
import { checkReleaseCommit, checkReleasePullRequest, pushedReleaseCommits, releaseTag } from './release-sums.mjs';

const USAGE = 'give --pull-request, or the release commits to check: --pushed <before>..<after>, --release-shas <json>, --release-commit <sha>';
const RELEASE_SHAS_USAGE = '--release-shas lists the commits release-please tagged for a push: give it with --pushed <before>..<after>, or check commits with --release-commit';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      'pull-request': { type: 'boolean', default: false },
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
  if (values.pushed !== undefined) {
    const [before, after, ...rest] = values.pushed.split('..');
    if (rest.length > 0 || !before || !after || [before, after].some(revision => revision.startsWith('-'))) {
      throw new Error(`--pushed takes <before>..<after>, not ${JSON.stringify(values.pushed)}`);
    }
    values.pushed = { before, after };
  }
  const tagged = values['release-shas'];
  values['release-shas'] = releaseShas(tagged);
  // release_shas is a push's release-please output; it comes with the push.
  if (tagged !== undefined && values.pushed === undefined) throw new Error(RELEASE_SHAS_USAGE);
  return values;
}

// releaseShas reads the release-please job's release_shas output: a JSON
// array of commits, or empty when it created no release or failed.
function releaseShas(text) {
  if (text === undefined || text === '') return [];
  let shas;
  try {
    shas = JSON.parse(text);
  } catch {
    shas = undefined;
  }
  if (!Array.isArray(shas) || !shas.every(sha => typeof sha === 'string' && /^[0-9a-f]{40}$/.test(sha))) {
    throw new Error(`--release-shas takes a JSON array of commit SHAs, not ${JSON.stringify(text)}`);
  }
  return shas;
}

async function main() {
  const args = parseOptions();
  const annotate = process.env.GITHUB_ACTIONS === 'true';
  const fail = text => {
    console.log(annotate ? `::error title=go.work.sum::${escapeData(text)}` : `error: ${text}`);
    process.exitCode = 1;
  };
  // The lines go.work.sum must hold: a workspace go.sum holds the rest.
  const counted = ({ sums, releases }) => {
    const held = sums.filter(sum => sum.heldIn === undefined).length;
    return `the ${held} go.mod ${held === 1 ? 'checksum' : 'checksums'} its release of ${releases.length} ${releases.length === 1 ? 'module' : 'modules'} requires`;
  };
  const lines = ({ add, remove }) => [...remove.map(line => `- ${line}`), ...add.map(line => `+ ${line}`)].join('\n');

  if (args['pull-request']) {
    // release-please names the one release PR of a manifest by its target
    // branch; only this check needs release-please itself.
    const { BranchName } = await import('release-please/build/src/util/branch-name.js');
    const releaseBranch = BranchName.ofTargetBranch(args.branch).toString();
    const result = await checkReleasePullRequest(args.checkout, { remote: args.remote, branch: args.branch, releaseBranch });
    const at = `${releaseBranch} at ${result.head}, merged into ${args.remote}/${args.branch} at ${result.target}`;
    if (result.conflict) {
      fail(`release PR conflicts with ${args.branch}; wait for release-please to rebuild it (${at})`);
    } else if (result.releases.length === 0) {
      fail(`release PR releases nothing: the merge changes no version in .release-please-manifest.json (${at})`);
    } else if (result.add.length > 0 || result.remove.length > 0) {
      fail(`release PR's merge does not hold in go.work.sum the go.mod checksums its release requires (${at}). Rebuild the release PR (push to ${args.branch}, or rerun the release-please workflow's release-pr job) rather than editing it:\n${lines(result)}`);
    } else {
      console.log(`go.work.sum: ${at}, holds ${counted(result)}; merge it with --match-head-commit ${result.head}`);
    }
    return;
  }

  const pushed = args.pushed === undefined ? [] : pushedReleaseCommits(args.checkout, { remote: args.remote, ...args.pushed });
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
      fail(`go.work.sum at ${result.commit} does not hold the go.mod checksums its release requires. Commit the change to ${args.branch}'s go.work.sum; the tags stand:\n${lines(result)}`);
    } else {
      console.log(`go.work.sum at ${result.commit} holds ${counted(result)}`);
    }
  }
}

// A workflow command's message ends at its line; GitHub decodes these.
const escapeData = text => text.replaceAll('%', '%25').replaceAll('\r', '%0D').replaceAll('\n', '%0A');

main().catch(err => {
  console.error(`check-release-sums failed: ${err.message ?? err}`);
  process.exitCode = 2;
});
