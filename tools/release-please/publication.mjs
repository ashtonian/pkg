// Which release of a path a push's run of the release-please workflow
// publishes to npm (CONTRIBUTING.md, "Quarry SDK publication"). npm provenance
// attests the run's own commit, so a run publishes the release tagged at its
// commit, whichever run's release-please job created the tag. A release
// tagged at a commit the push brought before its head has no run of its own;
// the run reports it as refused, with the runs that publish it from its tag.
// So is one the run's release-please job tagged at a commit an earlier push
// brought, once no run on that commit publishes it (runs.mjs).
import { execFileSync, spawnSync } from 'node:child_process';
import { compareSemver } from './gomod.mjs';
import { pushedReleaseCommits, releaseTag } from './release-sums.mjs';

// A release-please version: semver, as release-please's Version parses it.
const VERSION = String.raw`\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?`;

const escapeRegExp = text => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

const gitIn = repoDir => (...args) => execFileSync('git', ['-C', repoDir, ...args], { encoding: 'utf8', maxBuffer: 64 << 20 });

// The tags of path's releases, <path>/v<semver>: tags of other paths,
// including those below path (quarry/sdk/v1.0.0 for quarry), are not.
const releaseTagPattern = path => new RegExp(`^${escapeRegExp(releaseTag({ path, version: '' }))}${VERSION}$`);
const tagRefs = path => `refs/tags/${path === '.' ? '' : `${path}/`}`;

// byCommit maps each commit to the release tags of path that name it, from
// [tag, object, peeled] triples: an annotated tag by the commit it peels to.
function byCommit(path, refs) {
  const pattern = releaseTagPattern(path);
  const map = new Map();
  for (const [tag, object, peeled] of refs) {
    if (!pattern.test(tag)) continue;
    const commit = peeled || object;
    map.set(commit, [...(map.get(commit) ?? []), tag]);
  }
  return map;
}

// releaseTagsByCommit maps each commit to the tags of path's releases that
// name it, as the clone's tags are.
export function releaseTagsByCommit(repoDir, path) {
  const refs = gitIn(repoDir)('for-each-ref', '--format=%(refname:strip=2)%00%(objectname)%00%(*objectname)', tagRefs(path));
  return byCommit(path, refs.split('\n').filter(Boolean).map(line => line.split('\0')));
}

// remoteReleaseTags maps each commit to the tags of path's releases that name
// it, as remote has them now, whatever the clone fetched: git ls-remote lists
// an annotated tag twice, the second time peeled (<tag>^{}).
export function remoteReleaseTags(repoDir, { path, remote = 'origin' }) {
  const listed = gitIn(repoDir)('ls-remote', '--tags', remote, `${tagRefs(path)}*`);
  const objects = new Map();
  const peeled = new Map();
  for (const line of listed.split('\n').filter(Boolean)) {
    const [object, ref] = line.split('\t');
    const tag = ref.slice('refs/tags/'.length);
    if (tag.endsWith('^{}')) peeled.set(tag.slice(0, -'^{}'.length), object);
    else objects.set(tag, object);
  }
  return byCommit(path, [...objects].map(([tag, object]) => [tag, object, peeled.get(tag)]));
}

// isAncestor says whether commit is before's or one of its ancestors.
function isAncestor(repoDir, commit, before) {
  const { status, stderr } = spawnSync('git', ['-C', repoDir, 'merge-base', '--is-ancestor', commit, before], { encoding: 'utf8' });
  if (status === 0 || status === 1) return status === 0;
  throw new Error(`git merge-base --is-ancestor ${commit} ${before}: ${stderr.trim() || `exit ${status}`}`);
}

const versionOf = (path, tag) => tag.slice(releaseTag({ path, version: '' }).length);

// latestRelease is the {tag, version, commit} of path's highest release
// tagged at before or one of its ancestors, or undefined when it has none.
export function latestRelease(repoDir, path, before) {
  let latest;
  for (const [commit, tags] of releaseTagsByCommit(repoDir, path)) {
    for (const tag of tags) {
      const version = versionOf(path, tag);
      if (latest !== undefined && compareSemver(`v${version}`, `v${latest.version}`) <= 0) continue;
      if (!isAncestor(repoDir, commit, before)) continue;
      latest = { tag, version, commit };
    }
  }
  return latest;
}

// isPrerelease says whether a release tag of path names a pre-release, which
// is never published: publication is stable-only.
export const isPrerelease = (path, tag) => versionOf(path, tag).includes('-');

// releaseAt is the {tag, commit} of path's release tagged at commit, in
// tags (releaseTagsByCommit's or remoteReleaseTags'), as a list of none or
// one; a commit tagged twice throws.
function releaseAt(tags, path, commit) {
  const found = tags.get(commit) ?? [];
  if (found.length > 1) throw new Error(`${commit} is tagged ${found.join(' and ')}: a release commit releases one version of ${path}`);
  return found.map(tag => ({ tag, commit }));
}

// publication returns what a push's run publishes of path: tag, the stable
// release tagged at after ('' for none); refused, the {tag, commit} of each
// release tagged at a release commit the push brought before after, oldest
// first, then a pre-release tagged at after, or before the push by this run;
// and of the commits tagged (the run's release_shas), earlier, the {tag,
// commit} of each stable release at a commit before the push, whose own
// push's run may still publish it, and later, those at a commit after the
// push, whose own push's run is to come. The clone needs the push's history
// and the tags release-please created; a shallow one fetches both
// (pushedReleaseCommits).
export function publication(repoDir, { path, remote = 'origin', before, after, tagged = [] }) {
  const commits = pushedReleaseCommits(repoDir, { remote, before, after });
  const head = gitIn(repoDir)('rev-parse', '--verify', `${after}^{commit}`).trim();
  const tags = releaseTagsByCommit(repoDir, path);
  const released = commit => releaseAt(tags, path, commit);
  const stable = release => !isPrerelease(path, release.tag);
  const atHead = released(head);
  const outside = [...new Set(tagged)].filter(commit => commit !== head && !commits.includes(commit)).flatMap(released);
  const beforePush = outside.filter(release => isAncestor(repoDir, release.commit, before));
  return {
    head,
    tag: atHead.filter(stable)[0]?.tag ?? '',
    refused: [
      ...commits.filter(commit => commit !== head).flatMap(released),
      ...atHead.filter(release => !stable(release)),
      ...beforePush.filter(release => !stable(release)),
    ],
    earlier: beforePush.filter(stable),
    later: outside.filter(release => !isAncestor(repoDir, release.commit, before)),
  };
}

// earlierPublication asks runsOf (runs.mjs's actionsRuns) for the runs on
// each earlier release's commit: {...release, runs} with each run's verdict,
// or {...release, error} when they could not be read.
export function earlierPublication(earlier, runsOf) {
  return Promise.all(earlier.map(async release => {
    try {
      return { ...release, runs: await runsOf(release.commit) };
    } catch (error) {
      return { ...release, error };
    }
  }));
}

// unpublishedEarlier keeps the earlier releases no run publishes: a lookup
// that failed refuses its release.
export const unpublishedEarlier = settled => settled.filter(release => release.error || !release.runs.some(run => run.publishes));

// How a refused release is published: a dispatch of the workflow at the
// tag, whose run's commit is the release's, and whose publish job runs CI's
// SDK checks at the tag first.
export const howToPublish = (tag, repository) => `Publish it with gh workflow run release-please.yml -R ${repository} --ref ${tag} -f tag=${tag} -f publish=true, `
  + 'which runs the SDK checks at the tag before it publishes';

// refusal says why a refused release is not published and how to publish it;
// a pre-release, never published, says so instead.
export function refusal({ tag, commit }, { path, repository, head }) {
  if (isPrerelease(path, tag)) {
    return `${tag} is not published: publication is stable-only, and ${tag} at ${commit} is a pre-release. Delete its tag and GitHub release, or release a stable version`;
  }
  return `${tag} is not published: npm provenance attests a run's own commit, and this push brought ${commit} before its head ${head}, so no run publishes it. ${howToPublish(tag, repository)}`;
}

// earlierRefusal says why an earlier release no run publishes is refused, from
// earlierPublication's account of its commit's runs of workflow.
export function earlierRefusal({ tag, commit, runs, error }, { repository, workflow }) {
  const reason = error ? `its runs of ${workflow} could not be read (${error.message}), so none is known to publish it`
    : runs.length === 0 ? `it has no push run of ${workflow}`
      : `no push run of ${workflow} on it publishes it (${runs.map(run => `run ${run.id}: ${run.state}`).join('; ')})`;
  return `${tag} is not published: this run's release-please job tagged it at ${commit}, which an earlier push brought, and ${reason}. ${howToPublish(tag, repository)}`;
}

// What a run's publish job's result says it did, for the line below.
const PUBLISH_RESULTS = { failure: 'failed', cancelled: 'was cancelled', skipped: 'was skipped', '': 'did not run' };

// checkPublished is a push's last word on the release of path tagged at its
// commit, from tags as the remote has them now (remoteReleaseTags), so a
// release another run tagged after this run's selection counts too. It is
// published when this run's publish job succeeded (publishResult) or the
// registry holds its version (hasVersion): a dispatch, an earlier attempt,
// or this publish job before a later step failed published it. It returns
// {tag, ok, message}; a pre-release is never published, and a registry it
// cannot read leaves the release unpublished.
export async function checkPublished({ path, commit, tags, publishResult, hasVersion, repository }) {
  const [release] = releaseAt(tags, path, commit);
  if (release === undefined) return { tag: '', ok: true, message: `${path}: no release is tagged at ${commit}; nothing to publish` };
  const { tag } = release;
  if (isPrerelease(path, tag)) return { tag, ok: false, message: refusal(release, { path, repository, head: commit }) };
  if (publishResult === 'success') return { tag, ok: true, message: `${path}: ${tag} at ${commit} is published by this run` };
  const outcome = `this run's publish job ${PUBLISH_RESULTS[publishResult] ?? `concluded ${publishResult}`}`;
  let held;
  try {
    held = await hasVersion(versionOf(path, tag));
  } catch (error) {
    return { tag, ok: false, message: `${tag} at ${commit} is not known to be published: ${outcome}, and the registry could not be read (${error.message}). ${howToPublish(tag, repository)}` };
  }
  if (held) return { tag, ok: true, message: `${path}: ${tag} at ${commit} is on the registry (${outcome})` };
  return { tag, ok: false, message: `${tag} at ${commit} is not published: ${outcome}. ${howToPublish(tag, repository)}` };
}
