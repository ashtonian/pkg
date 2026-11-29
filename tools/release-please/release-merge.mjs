// Merges the open release PR, make release-merge's: it runs make
// release-pr-check's check, then merges the release PR at the head that
// check passed and no other (gh pr merge --match-head-commit), as a merge
// commit whose subject is the release PR's title and number with an empty
// body. A release PR the check refuses, or one whose head on GitHub is not
// the head it checked, is not merged. --dry-run prints the gh command instead.
//
//   node tools/release-please/release-merge.mjs [--repo owner/name] [--remote origin] [--branch main] [--checkout .] [--dry-run]
import { spawnSync } from 'node:child_process';
import { parseArgs } from 'node:util';
import { GITHUB_API_URL, githubApi } from './github-api.mjs';
import { checkReleasePullRequest, releasePullRequestOptions, releasePullRequestVerdict } from './release-sums.mjs';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      repo: { type: 'string', default: process.env.GITHUB_REPOSITORY },
      remote: { type: 'string', default: 'origin' },
      branch: { type: 'string', default: 'main' },
      checkout: { type: 'string', default: '.' },
      'dry-run': { type: 'boolean', default: false },
    },
    allowPositionals: false,
  });
  if (!/^[^/\s]+\/[^/\s]+$/.test(values.repo ?? '')) throw new Error(`give --repo owner/name, or set GITHUB_REPOSITORY (got ${JSON.stringify(values.repo)})`);
  return values;
}

// An argument as a POSIX shell reads it back.
const shellWord = arg => (/^[\w@%+=:,./-]+$/.test(arg) ? arg : `'${arg.replaceAll("'", "'\\''")}'`);

// The open release PR from releaseBranch into branch, or why there is not one.
async function openReleasePullRequest(api, repository, branch, releaseBranch) {
  const owner = repository.split('/')[0];
  const endpoint = `repos/${repository}/pulls`;
  const query = { state: 'open', head: `${owner}:${releaseBranch}`, base: branch };
  const pulls = await api.get(endpoint, query);
  if (!Array.isArray(pulls)) throw new Error(`GET ${api.url(endpoint, query)}: the answer is not a list`);
  if (pulls.length !== 1) return { refused: `${pulls.length === 0 ? 'no open release PR' : `${pulls.length} open release PRs`} from ${releaseBranch} into ${branch}` };
  const [pull] = pulls;
  if (!Number.isInteger(pull?.number) || typeof pull.head?.sha !== 'string') throw new Error(`GET ${api.url(endpoint, query)}: no number and head commit for the release PR`);
  return { number: pull.number, head: pull.head.sha };
}

async function main() {
  const args = parseOptions();
  const refuse = (text, number) => {
    console.log(`error: ${text}`);
    console.log(number === undefined ? 'nothing merged' : `release PR #${number} not merged`);
    process.exitCode = 1;
  };
  const api = githubApi({ apiUrl: process.env.GITHUB_API_URL || GITHUB_API_URL, token: process.env.GITHUB_TOKEN });
  const options = await releasePullRequestOptions({ api, repository: args.repo, remote: args.remote, branch: args.branch, env: process.env });
  const pull = await openReleasePullRequest(api, args.repo, args.branch, options.releaseBranch);
  if (pull.refused !== undefined) return refuse(pull.refused);

  const result = await checkReleasePullRequest(args.checkout, options);
  const verdict = releasePullRequestVerdict(result, options);
  if (!verdict.ok) return refuse(verdict.text, pull.number);
  // GitHub's head and the one fetched differ when a rebuild lands between the two reads.
  if (pull.head !== result.head) {
    return refuse(`release PR #${pull.number}'s head on GitHub is ${pull.head}, not ${result.head}, the head the check read from ${args.remote}; run it again`, pull.number);
  }
  console.log(verdict.text);

  const merge = ['pr', 'merge', String(pull.number), '-R', args.repo, '--merge', '--match-head-commit', result.head, '--subject', `${result.title} (#${pull.number})`, '--body', ''];
  const command = ['gh', ...merge].map(shellWord).join(' ');
  if (args['dry-run']) {
    console.log(`dry run, not merging: ${command}`);
    return;
  }
  console.log(`merging: ${command}`);
  const gh = spawnSync('gh', merge, { stdio: 'inherit' });
  if (gh.error) throw new Error(`running gh: ${gh.error.message}`);
  if (gh.status !== 0) throw new Error(`gh pr merge exited ${gh.status ?? gh.signal}; the release PR is not merged unless gh says so above`);
}

main().catch(err => {
  console.error(`release-merge failed: ${err.message}`);
  process.exitCode = 2;
});
