// Checks the go.mod checksums a release requires in go.work.sum (README.md,
// "go.work.sum"): the release PR's merge before it happens, from make
// release-pr-check, and a release commit's after its release is tagged,
// from the release-please workflow.
//
//   node tools/release-please/check-release-sums.mjs --pull-request [--remote origin] [--branch main]
//   node tools/release-please/check-release-sums.mjs --release-commit <sha>
import { parseArgs } from 'node:util';
import { checkReleaseCommit, checkReleasePullRequest } from './release-sums.mjs';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      'pull-request': { type: 'boolean', default: false },
      'release-commit': { type: 'string' },
      remote: { type: 'string', default: 'origin' },
      branch: { type: 'string', default: 'main' },
      checkout: { type: 'string', default: '.' },
    },
  });
  if (values['pull-request'] === (values['release-commit'] !== undefined)) throw new Error('give one of --pull-request and --release-commit <sha>');
  return values;
}

async function main() {
  const args = parseOptions();
  const annotate = process.env.GITHUB_ACTIONS === 'true';
  const fail = text => {
    console.log(annotate ? `::error title=go.work.sum::${escapeData(text)}` : `error: ${text}`);
    process.exitCode = 1;
  };
  const counted = ({ sums, releases }) =>
    `the ${sums.length} go.mod ${sums.length === 1 ? 'checksum' : 'checksums'} its release of ${releases.length} ${releases.length === 1 ? 'module' : 'modules'} requires`;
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

  const result = await checkReleaseCommit(args.checkout, args['release-commit']);
  if (result.add.length > 0 || result.remove.length > 0) {
    fail(`go.work.sum at ${result.commit} does not hold the go.mod checksums its release requires. Commit the change to ${args.branch}'s go.work.sum; the tags stand:\n${lines(result)}`);
  } else {
    console.log(`go.work.sum at ${result.commit} holds ${counted(result)}`);
  }
}

// A workflow command's message ends at its line; GitHub decodes these.
const escapeData = text => text.replaceAll('%', '%25').replaceAll('\r', '%0D').replaceAll('\n', '%0A');

main().catch(err => {
  console.error(`check-release-sums failed: ${err.message ?? err}`);
  process.exitCode = 2;
});
