// Merges the open release PR, make release-merge's: it runs make
// release-pr-check's check, then merges the release PR at the head that
// check passed onto the main that check read, and no other. It makes the
// merge commit itself (parents: that main and that head; tree: the head's;
// subject: the release PR's title and number; signed with the merger's key)
// and pushes it with one atomic push that moves main to it and deletes the
// release branch, each under a lease on the commit the check read. GitHub
// refuses the whole push when either ref moved since, so a push to main in
// between, or a rebuild of the release PR, merges nothing (exit 1); GitHub
// marks the release PR merged by the push, as the merge commit (#478).
// A release PR the check refuses, one without the labels release-please
// tags a merged release PR by, or one whose head on GitHub is not the head it
// checked, is not merged (exit 1). Once pushed, it waits for GitHub to show
// the release PR merged as the merge commit. --dry-run prints the commands
// instead.
//
//   node tools/release-please/release-merge.mjs [--repo owner/name] [--remote origin] [--branch main] [--checkout .] [--merged-wait 120] [--dry-run]
import { execFileSync, spawnSync } from 'node:child_process';
import { parseArgs } from 'node:util';
import { GITHUB_API_URL, githubApi } from './github-api.mjs';
import { awaitMergeCommit, parseMergedWait, releaseLabels } from './merged-release.mjs';
import { checkReleasePullRequest, releasePullRequestOptions, releasePullRequestVerdict } from './release-sums.mjs';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      repo: { type: 'string', default: process.env.GITHUB_REPOSITORY },
      remote: { type: 'string', default: 'origin' },
      branch: { type: 'string', default: 'main' },
      checkout: { type: 'string', default: '.' },
      'merged-wait': { type: 'string', default: '120' },
      'dry-run': { type: 'boolean', default: false },
    },
    allowPositionals: false,
  });
  if (!/^[^/\s]+\/[^/\s]+$/.test(values.repo ?? '')) throw new Error(`give --repo owner/name, or set GITHUB_REPOSITORY (got ${JSON.stringify(values.repo)})`);
  const mergedWaitMs = parseMergedWait(values['merged-wait']);
  return { ...values, mergedWaitMs };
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

// The refs remote holds now, by name, of those named; a ref it does not
// hold is undefined.
function remoteRefs(checkout, remote, ...refs) {
  const listed = execFileSync('git', ['-C', checkout, 'ls-remote', remote, ...refs], { encoding: 'utf8' });
  const held = new Map(listed.trim().split('\n').filter(Boolean).map(line => line.split('\t').reverse()));
  const named = Object.fromEntries(refs.map(ref => [ref, held.get(ref)]));
  return named;
}

// The state GitHub shows pull request number in: open or closed, and merged.
async function pullState(api, repository, number) {
  const endpoint = `repos/${repository}/pulls/${number}`;
  const pull = await api.get(endpoint);
  if (pull?.number !== number || typeof pull.state !== 'string') throw new Error(`GET ${api.url(endpoint)}: the answer is not pull request #${number} with its state`);
  const state = { state: pull.state, merged: pull.merged === true };
  return state;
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

  const mainRef = `refs/heads/${args.branch}`;
  const releaseRef = `refs/heads/${options.releaseBranch}`;
  const subject = `${result.title} (#${pull.number})`;
  const commitArgs = ['-C', args.checkout, 'commit-tree', '-S', '-p', result.target, '-p', result.head, '-m', subject, `${result.head}^{tree}`];
  // GitHub marks the release PR merged by a push of its merge unless the
  // same push moves the release branch, which closes it unmerged (#478).
  // Deleting the branch under a lease puts the head the check passed in the
  // same atomic update as main.
  const pushArgs = merge => ['-C', args.checkout, 'push', '--atomic', `--force-with-lease=${mainRef}:${result.target}`, `--force-with-lease=${releaseRef}:${result.head}`, args.remote, `${merge}:${mainRef}`, `:${releaseRef}`];
  if (args['dry-run']) {
    const merge = '<merge>';
    console.log(`dry run, not merging: ${['git', ...commitArgs].map(shellWord).join(' ')}, then ${['git', ...pushArgs(merge)].map(shellWord).join(' ')}`);
    return;
  }
  // The merge is made as the merger. git var reads the identity commit-tree
  // would, so a missing one is named as that rather than as a signing failure.
  for (const ident of ['GIT_AUTHOR_IDENT', 'GIT_COMMITTER_IDENT']) {
    try {
      execFileSync('git', ['-C', args.checkout, 'var', ident], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
    } catch (err) {
      const identity = new Error(`making the merge commit of ${result.head} onto ${result.target} as you: ${err.stderr?.trim() || err.message}. Set user.name and user.email (git config) and run it again; nothing merged`);
      throw identity;
    }
  }
  let merge;
  try {
    merge = execFileSync('git', commitArgs, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
  } catch (err) {
    const signing = new Error(`making the signed merge commit of ${result.head} onto ${result.target}: ${err.stderr?.trim() || err.message}. Set up commit signing (git config user.signingkey) and run it again; nothing merged`);
    throw signing;
  }
  const command = ['git', ...pushArgs(merge)].map(shellWord).join(' ');
  console.log(`merging: ${command}`);
  const push = spawnSync('git', pushArgs(merge), { stdio: 'inherit' });
  if (push.error) throw new Error(`running git push: ${push.error.message}`);

  // The push's report is not what GitHub kept: refusing an atomic push, it
  // can report a ref of it updated. The refs it holds now decide.
  let refs;
  try {
    refs = remoteRefs(args.checkout, args.remote, mainRef, releaseRef);
  } catch (err) {
    throw new Error(`reading ${args.remote}'s refs after pushing release PR #${pull.number}'s merge ${merge} (git push exited ${push.status ?? push.signal}): ${err.stderr?.trim() || err.message}. Whether it merged is unknown: once ${args.remote} answers, ${args.branch} at ${merge} means it merged (gh pr view ${pull.number} -R ${args.repo} --json state,mergeCommit), and anything else that nothing did`);
  }
  if (refs[mainRef] !== merge) {
    const moved = [];
    if (refs[mainRef] !== result.target) moved.push(`${args.branch} is at ${refs[mainRef]}, not ${result.target}, the ${args.branch} the check read`);
    if (refs[releaseRef] !== result.head) moved.push(`${options.releaseBranch} is at ${refs[releaseRef] ?? 'nothing'}, not ${result.head}, the head the check passed`);
    const why = moved.length > 0
      ? `${moved.join(', and ')}. Wait for release-pr to rebuild the release PR on ${args.branch}'s head, then run it again`
      : `git push exited ${push.status ?? push.signal}, and both refs are where the check read them. Read git's message above, then run it again`;
    // GitHub can close the release PR on the deletion of its branch in a
    // push it then refuses (#478); the branch remains, so reopen it.
    let state;
    try {
      state = await pullState(api, args.repo, pull.number);
    } catch (err) {
      throw new Error(`GitHub refused the merge's push: ${why}. Reading release PR #${pull.number}'s state after it: ${err.message}; GitHub can close it on a refused push, so check it is open (gh pr view ${pull.number} -R ${args.repo} --json state) and reopen it if not`, { cause: err });
    }
    if (state.state === 'closed' && !state.merged && refs[releaseRef] !== undefined) {
      const reopen = spawnSync('gh', ['pr', 'reopen', String(pull.number), '-R', args.repo], { stdio: 'inherit' });
      if (reopen.error || reopen.status !== 0) {
        throw new Error(`GitHub refused the merge's push: ${why}. It closed release PR #${pull.number} on that push, and reopening it failed (${reopen.error?.message ?? `gh pr reopen exited ${reopen.status ?? reopen.signal}`}): gh pr reopen ${pull.number} -R ${args.repo}`);
      }
      console.log(`GitHub closed release PR #${pull.number} on the refused push; reopened it`);
    }
    return refuse(`GitHub refused the merge's push: ${why}`, pull.number);
  }
  if (refs[releaseRef] !== undefined) {
    throw new Error(`the push moved ${args.branch} to ${merge}, but ${options.releaseBranch} is at ${refs[releaseRef]}, where the same atomic push deleted it: read gh pr view ${pull.number} -R ${args.repo} before anything else merges`);
  }
  const pushed = `pushed release PR #${pull.number}'s merge ${merge} onto ${result.target}`;
  const view = `read gh pr view ${pull.number} -R ${args.repo} --json state,mergeCommit`;
  let shown;
  try {
    shown = await awaitMergeCommit(api, args.repo, { number: pull.number, timeoutMs: args.mergedWaitMs });
  } catch (err) {
    throw new Error(`${pushed}, but ${err.message}. release-please tags it only once GitHub shows it merged as ${merge}: ${view}`, { cause: err });
  }
  if (shown !== merge) {
    throw new Error(`${pushed}, but GitHub shows it merged as ${shown}. release-please tags it only once GitHub shows it merged as ${merge}: ${view}`);
  }
  console.log(`merged release PR #${pull.number} as ${merge} onto ${result.target}`);
}

main().catch(err => {
  console.error(`release-merge failed: ${err.message}`);
  process.exitCode = 2;
});
