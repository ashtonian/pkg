// Merges the open release PR, make release-merge's: it runs make
// release-pr-check's check, then merges the release PR at the head that
// check passed onto the main that check read, and no other. It makes the
// merge commit itself (parents: that main and that head; tree: the head's;
// subject: the release PR's title and number; signed with the merger's key)
// and, unless a workflow run that rebuilds the release PR has yet to finish,
// pushes it in one atomic push that moves main to it under a lease on the
// main the check read and keeps the release branch under a lease on the head
// the check passed. A push to main after the check, or a rebuild of the
// release PR before the remote advertises its refs to the push, refuses the
// whole push, and nothing merges (exit 1). The push leaves the release
// branch in place, since GitHub handles a push that merges a pull request
// and deletes its branch in either order, and taking the deletion first
// closes it unmerged for good (#588); so the remote never checks the
// branch's lease itself, and a rebuild that lands as the push does is let
// through. It then waits for GitHub to show the release PR merged as the
// merge commit. Should GitHub keep showing it closed unmerged, or open at a
// rebuild with the merge's tree, it lands the release where it is: it merges
// a head main lacks, with the merge's tree, onto the merge, under a new
// release PR with the closed one's title, description and labels when GitHub
// closed it. --dry-run prints the merge's commands instead.
//
//   node tools/release-please/release-merge.mjs [--repo owner/name] [--remote origin] [--branch main] [--checkout .] [--merged-wait 120] [--settle-wait 10] [--dry-run]
import { execFileSync, spawnSync } from 'node:child_process';
import { parseArgs } from 'node:util';
import { GITHUB_API_URL, HttpError, githubApi } from './github-api.mjs';
import { awaitMergeCommit, parseMergedWait, parseWait, releaseLabels, watchPullRequest } from './merged-release.mjs';
import { checkReleasePullRequest, releasePullRequestOptions, releasePullRequestVerdict } from './release-sums.mjs';
import { incompleteRuns } from './runs.mjs';

// The workflows whose runs rebuild the release PR: release-pr's, which
// builds it, and release-please's for a push to the target branch, each of
// which starts a release-pr run when it completes.
const RELEASE_WORKFLOW = 'release-please.yml';
const RELEASE_PR_WORKFLOW = 'release-pr.yml';

// Where an Operations entry of tools/release-please/README.md says what to do.
const LEFT_UNMERGED = 'follow "release PR left unmerged" in tools/release-please/README.md\'s Operations';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      repo: { type: 'string', default: process.env.GITHUB_REPOSITORY },
      remote: { type: 'string', default: 'origin' },
      branch: { type: 'string', default: 'main' },
      checkout: { type: 'string', default: '.' },
      'merged-wait': { type: 'string', default: '120' },
      'settle-wait': { type: 'string', default: '10' },
      'dry-run': { type: 'boolean', default: false },
    },
    allowPositionals: false,
  });
  if (!/^[^/\s]+\/[^/\s]+$/.test(values.repo ?? '')) throw new Error(`give --repo owner/name, or set GITHUB_REPOSITORY (got ${JSON.stringify(values.repo)})`);
  const mergedWaitMs = parseMergedWait(values['merged-wait']);
  const settleWaitMs = parseWait('--settle-wait', values['settle-wait']);
  // The settle wait runs within the merged wait, from GitHub's first answer.
  if (settleWaitMs >= mergedWaitMs) throw new Error(`--settle-wait must be less than --merged-wait, got ${values['settle-wait']} and ${values['merged-wait']}`);
  return { ...values, mergedWaitMs, settleWaitMs };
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

// The runs that rebuild the release PR once they finish: release-pr's own,
// and release-please's for a push to branch, whose completion starts one.
async function rebuildsToCome(api, repository, branch) {
  const releases = await incompleteRuns(api, repository, RELEASE_WORKFLOW, { event: 'push', branch });
  const rebuilds = await incompleteRuns(api, repository, RELEASE_PR_WORKFLOW);
  const runs = [...releases, ...rebuilds];
  return runs;
}

// The refs remote holds now, by name, of those named; a ref it does not
// hold is undefined.
function remoteRefs(checkout, remote, ...refs) {
  const listed = execFileSync('git', ['-C', checkout, 'ls-remote', remote, ...refs], { encoding: 'utf8' });
  const held = new Map(listed.trim().split('\n').filter(Boolean).map(line => line.split('\t').reverse()));
  const named = Object.fromEntries(refs.map(ref => [ref, held.get(ref)]));
  return named;
}

// The arguments of one atomic git push of updates, each {ref, from, to}:
// under a lease on each ref at from (undefined: the ref must not exist), it
// moves the ref to to. An update whose to is its from only holds its lease:
// git sends nothing for that ref, and refuses the whole push when the remote
// shows it elsewhere.
function pushArgs(checkout, remote, updates) {
  const leases = updates.map(({ ref, from }) => `--force-with-lease=${ref}:${from ?? ''}`);
  const refspecs = updates.map(({ ref, to }) => `${to}:${ref}`);
  const args = ['-C', checkout, 'push', '--atomic', ...leases, remote, ...refspecs];
  return args;
}

// Whether commit is an ancestor of (or is) the commit of, in checkout; a
// commit checkout lacks is none of its commit's ancestors.
const isAncestor = (checkout, commit, of) => spawnSync('git', ['-C', checkout, 'merge-base', '--is-ancestor', commit, of]).status === 0;

// GitHub's verdict on release PR number once its merge at head has landed:
// {merged}, the commit GitHub shows it merged as; or, once GitHub has kept
// showing it so for settleMs, {closed: pull} for one closed unmerged, or
// {moved}, the head of one still open at a head other than the one merged.
// It throws when GitHub shows none of these within timeoutMs.
async function releaseVerdict(api, repository, { number, head, timeoutMs, settleMs }) {
  let unmergedSince;
  const settled = (pull, now) => {
    if (pull.merged === true) return { merged: pull.merge_commit_sha };
    const closed = pull.state === 'closed';
    const moved = !closed && pull.head?.sha !== head;
    if (!closed && !moved) {
      unmergedSince = undefined;
      return undefined;
    }
    unmergedSince ??= now;
    if (now - unmergedSince < settleMs) return undefined;
    const verdict = closed ? { closed: pull } : { moved: pull.head?.sha };
    return verdict;
  };
  const verdict = await watchPullRequest(api, repository, { number, timeoutMs, settled });
  return verdict;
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
  const labels = releaseLabels(args.checkout, result.target);
  const missing = labels.filter(label => !pull.labels.includes(label));
  if (missing.length > 0) {
    const names = missing.map(label => `'${label}'`).join(', ');
    return refuse(`release PR #${pull.number} lacks ${names}, which release-please finds a merged release PR by: merged, it would never be tagged. Add it (gh pr edit ${pull.number} -R ${args.repo} --add-label ${names}) and run it again`, pull.number);
  }
  console.log(verdict.text);

  const mainRef = `refs/heads/${args.branch}`;
  const releaseRef = `refs/heads/${options.releaseBranch}`;
  const git = (...gitArgs) => execFileSync('git', ['-C', args.checkout, ...gitArgs], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
  const commitArgs = (tree, parents, message) => ['-C', args.checkout, 'commit-tree', '-S', ...parents.flatMap(parent => ['-p', parent]), '-m', message, tree];
  // Signs as the merger; it throws naming what, with git's reason.
  const makeCommit = (commit, what) => {
    try {
      return execFileSync('git', commit, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
    } catch (err) {
      const signing = new Error(`making the signed ${what}: ${err.stderr?.trim() || err.message}`);
      throw signing;
    }
  };
  // Main moved from onto to merge, the release branch held at head.
  const mergeUpdates = (merge, onto, head) => [{ ref: mainRef, from: onto, to: merge }, { ref: releaseRef, from: head, to: head }];
  const command = updates => ['git', ...pushArgs(args.checkout, args.remote, updates)].map(shellWord).join(' ');
  // Runs the push after printing it. What the remote holds afterwards says
  // what it did, not git's report, which can show a ref of a refused atomic
  // push as updated (#478).
  const push = (label, updates) => {
    console.log(`${label}: ${command(updates)}`);
    const pushed = spawnSync('git', pushArgs(args.checkout, args.remote, updates), { stdio: 'inherit' });
    if (pushed.error) throw new Error(`running git push: ${pushed.error.message}`);
    return pushed.status ?? pushed.signal;
  };
  const view = number => `gh pr view ${number} -R ${args.repo} --json state,mergeCommit`;
  // Whether main, at tip on the remote, holds commit: another push can land
  // on a merge before the remote's refs are read.
  const holds = (tip, commit) => {
    if (tip === undefined) return false;
    if (tip === commit) return true;
    git('fetch', '-q', args.remote, mainRef);
    const fetched = git('rev-parse', 'FETCH_HEAD');
    return isAncestor(args.checkout, commit, fetched);
  };
  // A rebuild of the release PR in flight would refuse the push, or, landing
  // as it does, leave GitHub showing the release PR at a head the merge does
  // not hold. Refuse while one is to come, as close to the push as can be.
  const refuseRebuild = async () => {
    let runs;
    try {
      runs = await rebuildsToCome(api, args.repo, args.branch);
    } catch (err) {
      throw new Error(`reading the workflow runs that would rebuild release PR #${pull.number}: ${err.message}; nothing merged`, { cause: err });
    }
    if (runs.length === 0) return false;
    const named = runs.map(run => `${run.name ?? run.path} run ${run.id} (${run.status.replaceAll('_', ' ')}, ${run.html_url})`).join(', ');
    refuse(`release PR #${pull.number} is still to be rebuilt: ${named}. A release-pr run rebuilds it once each release-please run of a push to ${args.branch} completes; wait for them, then run it again`, pull.number);
    return true;
  };

  const mergeArgs = commitArgs(`${result.head}^{tree}`, [result.target, result.head], `${result.title} (#${pull.number})`);
  if (args['dry-run']) {
    if (await refuseRebuild()) return;
    console.log(`dry run, not merging: ${['git', ...mergeArgs].map(shellWord).join(' ')}, then ${command(mergeUpdates('<merge>', result.target, result.head))}`);
    return;
  }
  // The merge is made as the merger. git var reads the identity commit-tree
  // would, so a missing one is named as that rather than as a signing failure.
  for (const ident of ['GIT_AUTHOR_IDENT', 'GIT_COMMITTER_IDENT']) {
    try {
      git('var', ident);
    } catch (err) {
      const identity = new Error(`making the merge commit of ${result.head} onto ${result.target} as you: ${err.stderr?.trim() || err.message}. Set user.name and user.email (git config) and run it again; nothing merged`);
      throw identity;
    }
  }
  let merge;
  try {
    merge = makeCommit(mergeArgs, `merge commit of ${result.head} onto ${result.target}`);
  } catch (err) {
    throw new Error(`${err.message}. Set up commit signing (git config user.signingkey) and run it again; nothing merged`, { cause: err });
  }
  if (await refuseRebuild()) return;

  const status = push('merging', mergeUpdates(merge, result.target, result.head));
  let refs;
  let mergeLanded;
  try {
    refs = remoteRefs(args.checkout, args.remote, mainRef, releaseRef);
    mergeLanded = holds(refs[mainRef], merge);
  } catch (err) {
    throw new Error(`reading ${args.remote}'s refs after pushing release PR #${pull.number}'s merge ${merge} (git push exited ${status}): ${err.stderr?.trim() || err.message}. Whether it merged is unknown: once ${args.remote} answers, ${args.branch} at or past ${merge} means it merged (${view(pull.number)}), and anything else that nothing did`);
  }
  if (mergeLanded && refs[mainRef] !== merge) console.log(`${args.branch} moved on to ${refs[mainRef]} after the merge ${merge} landed`);
  if (!mergeLanded) {
    const moved = [];
    if (refs[mainRef] !== result.target) moved.push(`${args.branch} is at ${refs[mainRef]}, not ${result.target}, the ${args.branch} the check read`);
    if (refs[releaseRef] !== result.head) moved.push(`${options.releaseBranch} is at ${refs[releaseRef] ?? 'nothing'}, not ${result.head}, the head the check passed`);
    const why = moved.length > 0
      ? `${moved.join(', and ')}. Wait for release-pr to rebuild the release PR on ${args.branch}'s head, then run it again`
      : `git push exited ${status}, and both refs are where the check read them. Read git's message above, then run it again`;
    return refuse(`GitHub refused the merge's push: ${why}`, pull.number);
  }

  const pushed = `pushed release PR #${pull.number}'s merge ${merge} onto ${result.target}`;
  let shown;
  try {
    shown = await releaseVerdict(api, args.repo, { number: pull.number, head: result.head, timeoutMs: args.mergedWaitMs, settleMs: args.settleWaitMs });
  } catch (err) {
    throw new Error(`${pushed}, but ${err.message}. release-please tags it only once GitHub shows it merged as ${merge}: read ${view(pull.number)}`, { cause: err });
  }
  if (shown.merged === merge) {
    console.log(`merged release PR #${pull.number} as ${merge} onto ${result.target}`);
    return;
  }
  if (shown.merged !== undefined) {
    throw new Error(`${pushed}, but GitHub shows it merged as ${shown.merged}. release-please tags it only once GitHub shows it merged as ${merge}: read ${view(pull.number)}`);
  }

  // The release is on main as merge, and GitHub will not show the release PR
  // merged as it. A merge onto merge of a head main lacks, with merge's tree,
  // lands the release with nothing more in it: GitHub shows the release PR at
  // that head merged as that second merge, which release-please tags with the
  // release PR's notes. It lands only while main is at merge, and each push
  // holds main there, so nothing pushed since is released under those notes.
  const tree = git('rev-parse', `${merge}^{tree}`);
  const since = `for ${args.settleWaitMs / 1000} s since its merge ${merge} landed on ${args.branch}`;
  const stuck = shown.closed !== undefined
    ? `GitHub has shown release PR #${pull.number} closed unmerged ${since}`
    : `GitHub has shown release PR #${pull.number} at ${shown.moved}, not ${result.head}, ${since}: ${options.releaseBranch} moved as the merge landed`;
  const unlanded = `${stuck}. The release is on ${args.branch} as ${merge}, and release-please tags it only once GitHub shows a release PR merged with it`;
  const giveUp = (why, number) => new Unlanded(`${unlanded}, but ${why}. Merge nothing else and ${LEFT_UNMERGED}: read ${view(number)}`);
  try {
    await land();
  } catch (err) {
    if (err instanceof Unlanded) throw err;
    throw giveUp(err.message, pull.number);
  }

  // Lands the release: a merge onto merge of a head main lacks, with merge's tree.
  async function land() {
    const at = remoteRefs(args.checkout, args.remote, mainRef)[mainRef];
    if (at !== merge) throw giveUp(`${args.branch} is at ${at} now: another push landed on the merge, and a merge onto it would release that push's commits under the release PR's notes`, pull.number);
    const landing = shown.closed !== undefined ? await replacement(shown.closed) : movedHead(shown.moved);
    const landed = makeCommit(commitArgs(tree, [merge, landing.head], `${result.title} (#${landing.number})`), `merge commit of ${landing.head} onto ${merge}`);
    const status = push('merging', mergeUpdates(landed, merge, landing.head));
    const held = remoteRefs(args.checkout, args.remote, mainRef);
    if (held[mainRef] !== landed) {
      throw giveUp(`pushing ${landed}, the merge of release PR #${landing.number}'s head ${landing.head} onto it, was refused (git push exited ${status}; ${args.branch} is at ${held[mainRef]})`, landing.number);
    }
    let landedAs;
    try {
      landedAs = await awaitMergeCommit(api, args.repo, { number: landing.number, timeoutMs: args.mergedWaitMs });
    } catch (err) {
      throw giveUp(`after pushing ${landed}, the merge of release PR #${landing.number}'s head onto it, ${err.message}`, landing.number);
    }
    if (landedAs !== landed) throw giveUp(`after pushing ${landed}, the merge of release PR #${landing.number}'s head onto it, GitHub shows #${landing.number} merged as ${landedAs}`, landing.number);
    const replaced = landing.number === pull.number ? '' : `, in place of release PR #${pull.number}`;
    console.log(`merged release PR #${landing.number} as ${landed} onto ${merge}${replaced}`);
  }

  // The release PR's head when its branch moved as the merge landed: a
  // rebuild on the main the check read, as release-pr makes, holds merge's
  // tree; any other would tag notes for a release main does not hold.
  function movedHead(moved) {
    git('fetch', '-q', args.remote, releaseRef);
    const fetched = git('rev-parse', 'FETCH_HEAD');
    if (fetched !== moved) throw giveUp(`${options.releaseBranch} is at ${fetched} now`, pull.number);
    if (isAncestor(args.checkout, moved, merge)) throw giveUp(`${moved} is in ${args.branch} already`, pull.number);
    if (git('rev-parse', `${moved}^{tree}`) !== tree) throw giveUp(`${moved} does not hold the merge's tree, so a merge of it would not release what ${merge} does`, pull.number);
    console.log(`${stuck}; merging that head, which holds the merge's tree, onto ${merge}`);
    return { number: pull.number, head: moved };
  }

  // A new release PR in place of the closed one: GitHub refuses to reopen a
  // pull request whose head is in its base, whatever its branch holds since
  // (#588). The release branch moves to a commit with merge's tree on the
  // head merged, and the new release PR from it takes the closed one's
  // title, description and labels, which release-please tags it by; the
  // closed one loses those labels, so nothing waits for it to merge.
  async function replacement(closed) {
    console.log(`${stuck}; GitHub reopens no pull request whose head is in ${args.branch}, so a new release PR takes its place`);
    const tip = remoteRefs(args.checkout, args.remote, releaseRef)[releaseRef];
    if (tip !== undefined && !isAncestor(args.checkout, tip, merge)) throw giveUp(`${options.releaseBranch} is at ${tip}, a commit ${args.branch} lacks`, pull.number);
    const head = makeCommit(commitArgs(tree, [result.head], closed.title), `commit on ${result.head} for a new release PR`);
    const status = push('moving its branch', [{ ref: mainRef, from: merge, to: merge }, { ref: releaseRef, from: tip, to: head }]);
    const held = remoteRefs(args.checkout, args.remote, mainRef, releaseRef);
    if (held[releaseRef] !== head) {
      throw giveUp(`pushing ${options.releaseBranch} at ${head} was refused (git push exited ${status}; it is at ${held[releaseRef] ?? 'nothing'}, ${args.branch} at ${held[mainRef]})`, pull.number);
    }
    // The remote checks main's lease only before it advertises its refs.
    if (held[mainRef] !== merge) {
      throw giveUp(`${args.branch} moved on to ${held[mainRef]} as ${options.releaseBranch} moved to ${head}, and a merge onto it would release that push's commits under the release PR's notes`, pull.number);
    }
    const opened = await api.post(`repos/${args.repo}/pulls`, { title: closed.title, head: options.releaseBranch, base: args.branch, body: closed.body ?? '' });
    await api.post(`repos/${args.repo}/issues/${opened.number}/labels`, { labels });
    console.log(`opened release PR #${opened.number} from ${options.releaseBranch} at ${head}, with #${pull.number}'s title, description and labels`);
    for (const label of labels) {
      try {
        await api.remove(`repos/${args.repo}/issues/${pull.number}/labels/${encodeURIComponent(label)}`);
      } catch (err) {
        // A label already gone is what this wants.
        if (!(err instanceof HttpError && err.status === 404)) console.log(`warning: removing '${label}' from #${pull.number}: ${err.message}. Remove it (gh pr edit ${pull.number} -R ${args.repo} --remove-label '${label}'): the release-please run of ${merge} waits for a release PR carrying it to merge`);
      }
    }
    return { number: opened.number, head };
  }
}

// A merge that landed on main without GitHub showing a release PR merged
// with it.
class Unlanded extends Error {}

main().catch(err => {
  console.error(`release-merge failed: ${err.message}`);
  process.exitCode = 2;
});
