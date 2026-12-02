// Merges the open release PR, make release-merge's: it runs make
// release-pr-check's check, then merges the release PR at the head that
// check passed and no other (gh pr merge --match-head-commit), as a merge
// commit whose subject is the release PR's title and number with an empty
// body. A release PR the check refuses, one without the labels release-please
// tags a merged release PR by, or one whose head on GitHub is not the head it
// checked, is not merged (exit 1). GitHub's merge has a precondition on the
// head alone, so once merged it reads the merge commit back and exits 3 when
// it is not the checked head's merge onto the main the check read, listing
// the commits that landed in between. --dry-run prints the gh command instead.
//
//   node tools/release-please/release-merge.mjs [--repo owner/name] [--remote origin] [--branch main] [--checkout .] [--dry-run]
import { execFileSync, spawnSync } from 'node:child_process';
import { parseArgs } from 'node:util';
import { DEFAULT_LABELS } from 'release-please/build/src/manifest.js';
import { GITHUB_API_URL, githubApi } from './github-api.mjs';
import { checkReleasePullRequest, releasePullRequestOptions, releasePullRequestVerdict, releaseTag } from './release-sums.mjs';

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
  if (!Number.isInteger(pull?.number) || typeof pull.head?.sha !== 'string' || !Array.isArray(pull.labels)) {
    throw new Error(`GET ${api.url(endpoint, query)}: no number, head commit and labels for the release PR`);
  }
  return { number: pull.number, head: pull.head.sha, labels: pull.labels.map(label => label?.name) };
}

// The labels release-please finds a merged release PR by, and so tags it
// only with: the config's label at target, split as release-please splits
// it (manifest.js, parseConfig), else its default.
function releaseLabels(checkout, target) {
  const config = JSON.parse(execFileSync('git', ['-C', checkout, 'show', `${target}:release-please-config.json`], { encoding: 'utf8' }));
  return typeof config.label === 'string' ? config.label.split(',') : DEFAULT_LABELS;
}

// The commit GitHub merged the release PR as, the main it merged onto and
// the head it merged, or undefined while GitHub shows it unmerged.
async function mergedAs(api, repository, number) {
  const endpoint = `repos/${repository}/pulls/${number}`;
  const pull = await api.get(endpoint);
  if (pull?.merged !== true) return undefined;
  if (typeof pull.merge_commit_sha !== 'string') throw new Error(`GET ${api.url(endpoint)}: release PR #${number} is merged with no merge commit`);
  const commitEndpoint = `repos/${repository}/commits/${pull.merge_commit_sha}`;
  const commit = await api.get(commitEndpoint);
  if (commit?.sha !== pull.merge_commit_sha) throw new Error(`GET ${api.url(commitEndpoint)}: the answer is not that commit`);
  const [onto, head] = (commit.parents ?? []).map(parent => parent?.sha);
  if (typeof onto !== 'string' || typeof head !== 'string') throw new Error(`GET ${api.url(commitEndpoint)}: the merge commit has no two parents`);
  return { merge: pull.merge_commit_sha, onto, head };
}

// The first-parent commits of branch after target up to onto, as
// '<short sha> <subject>', fetched from remote into checkout.
function landedBetween(checkout, remote, branch, target, onto) {
  execFileSync('git', ['-C', checkout, 'fetch', '-q', remote, branch]);
  return execFileSync('git', ['-C', checkout, 'log', '--first-parent', '--format=%h %s', `${target}..${onto}`], { encoding: 'utf8' }).trim().split('\n').filter(Boolean);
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
  const missing = releaseLabels(args.checkout, result.target).filter(label => !pull.labels.includes(label));
  if (missing.length > 0) {
    const names = missing.map(label => `'${label}'`).join(', ');
    return refuse(`release PR #${pull.number} lacks ${names}, which release-please finds a merged release PR by: merged, it would never be tagged. Add it (gh pr edit ${pull.number} -R ${args.repo} --add-label ${names}) and run it again`, pull.number);
  }
  console.log(verdict.text);

  const ghArgs = ['pr', 'merge', String(pull.number), '-R', args.repo, '--merge', '--match-head-commit', result.head, '--subject', `${result.title} (#${pull.number})`, '--body', ''];
  const command = ['gh', ...ghArgs].map(shellWord).join(' ');
  if (args['dry-run']) {
    console.log(`dry run, not merging: ${command}`);
    return;
  }
  console.log(`merging: ${command}`);
  const gh = spawnSync('gh', ghArgs, { stdio: 'inherit' });
  if (gh.error) throw new Error(`running gh: ${gh.error.message}`);
  // gh can fail after GitHub has merged, as on a network error once the
  // merge is made, so GitHub's answer decides whether it is merged.
  const ghFailed = gh.status !== 0 ? `gh pr merge exited ${gh.status ?? gh.signal}` : undefined;
  let merged;
  try {
    merged = await mergedAs(api, args.repo, pull.number);
  } catch (err) {
    throw new Error(`${ghFailed ? `${ghFailed}, and ` : ''}reading release PR #${pull.number} back: ${err.message}. The check passed ${args.branch} at ${result.target} and head ${result.head}; if gh pr view ${pull.number} -R ${args.repo} shows it merged, its merge's parents must be those two: gh api repos/${args.repo}/commits/$(gh pr view ${pull.number} -R ${args.repo} --json mergeCommit -q .mergeCommit.oid) -q '[.parents[].sha]'`);
  }
  if (merged === undefined) {
    throw new Error(ghFailed ? `${ghFailed}, and GitHub shows release PR #${pull.number} unmerged` : `release PR #${pull.number} is not shown merged, though gh pr merge succeeded`);
  }
  if (ghFailed) console.log(`warning: ${ghFailed}, but GitHub shows release PR #${pull.number} merged as ${merged.merge}`);

  const { merge, onto, head } = merged;
  if (head !== result.head) {
    console.log(`error: GitHub merged release PR #${pull.number} as ${merge} with head ${head}, not ${result.head}, the head its check passed. Treat the release as unchecked before anything else merges: git fetch ${args.remote} ${args.branch}, then node tools/release-please/check-release-sums.mjs --release-commit ${merge}, and read who made each commit of ${result.target}..${head} (gh api repos/${args.repo}/commits/<sha> -q '[.author.login, .committer.login, .commit.verification.verified]')`);
    process.exitCode = 3;
    return;
  }
  if (onto !== result.target) {
    const tags = result.releases.map(releaseTag).join(', ');
    console.log(`error: release PR #${pull.number} merged as ${merge} onto ${onto}, not onto ${result.target}, the ${args.branch} its check read: a push to ${args.branch} landed between the check and the merge, so the release (${tags}) holds commits none of its release notes lists:`);
    try {
      for (const line of landedBetween(args.checkout, args.remote, args.branch, result.target, onto)) console.log(`  ${line}`);
    } catch (err) {
      console.log(`  (listing them failed: ${err.message.split('\n')[0]}; run git log --first-parent ${result.target}..${onto})`);
    }
    console.log(`Add them to those versions' GitHub release notes and CHANGELOG.md sections in a docs pull request (CONTRIBUTING.md, Releases). If one is a feature or a breaking change a version's bump does not cover, retract that version in its module's go.mod (and for quarry, npm deprecate @ashtonian/quarry@<version> "<reason>") and release the next. The release-sums job of the merge's release-please run checks its go.work.sum before CI runs: gh run list -R ${args.repo} -w release-please.yml -c ${merge}`);
    process.exitCode = 3;
    return;
  }
  console.log(`merged release PR #${pull.number} as ${merge} onto ${onto}`);
}

main().catch(err => {
  console.error(`release-merge failed: ${err.message}`);
  process.exitCode = 2;
});
