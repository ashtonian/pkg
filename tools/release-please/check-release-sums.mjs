// Checks the go.mod checksums a release requires in go.work.sum (README.md,
// "go.work.sum"): a release PR's before it merges, from make
// release-please-check, and a release commit's after its release is tagged,
// from the release-please workflow.
//
//   node tools/release-please/check-release-sums.mjs --pull-request [--head HEAD] [--remote origin] [--branch main]
//   node tools/release-please/check-release-sums.mjs --release-commit <sha>
import { parseArgs } from 'node:util';
import { checkReleaseCommit, checkReleasePullRequest, releaseTitle, treeReader } from './release-sums.mjs';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      'pull-request': { type: 'boolean', default: false },
      'release-commit': { type: 'string' },
      head: { type: 'string', default: 'HEAD' },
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

  let result;
  if (args['pull-request']) {
    const config = JSON.parse(await treeReader(args.checkout, args.head)('release-please-config.json'));
    result = await checkReleasePullRequest(args.checkout, { head: args.head, remote: args.remote, branch: args.branch, title: releaseTitle(config, args.branch) });
    if (!result.checked) {
      console.log(`go.work.sum: ${result.head} is not a release PR head; nothing to check`);
      return;
    }
    if (result.behind) {
      fail(`release PR is behind ${args.branch}: wait for release-please to rebuild it (${result.head} does not contain ${args.remote}/${args.branch} at ${result.target})`);
      return;
    }
  } else {
    result = await checkReleaseCommit(args.checkout, args['release-commit']);
  }

  const { commit, sums, releases, add, remove } = result;
  if (add.length > 0 || remove.length > 0) {
    const fix = args['pull-request']
      ? 'Rebuild the release PR (push to main, or rerun the release-please workflow\'s release-pr job) rather than editing it'
      : `Commit the change to ${args.branch}'s go.work.sum; the tags stand`;
    fail(`go.work.sum at ${commit} does not hold the go.mod checksums its release requires. ${fix}:\n${[...remove.map(line => `- ${line}`), ...add.map(line => `+ ${line}`)].join('\n')}`);
    return;
  }
  const current = args['pull-request'] ? `; the release PR contains ${args.remote}/${args.branch} at ${result.target}` : '';
  console.log(`go.work.sum at ${commit} holds the ${sums.length} go.mod ${sums.length === 1 ? 'checksum' : 'checksums'} its release of ${releases.length} ${releases.length === 1 ? 'module' : 'modules'} requires${current}`);
}

// A workflow command's message ends at its line; GitHub decodes these.
const escapeData = text => text.replaceAll('%', '%25').replaceAll('\r', '%0D').replaceAll('\n', '%0A');

main().catch(err => {
  console.error(`check-release-sums failed: ${err.stack ?? err}`);
  process.exitCode = 2;
});
