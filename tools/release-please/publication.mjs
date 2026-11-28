// Which release of a path a push's run of the release-please workflow
// publishes to npm (CONTRIBUTING.md, "Parse SDK publication"). npm provenance
// attests the run's own commit, so a run publishes the release tagged at its
// commit, whichever run's release-please job created the tag. A release
// tagged at a commit the push brought before its head has no run of its own;
// the run reports it as refused, with the runs that publish it from its tag.
import { execFileSync } from 'node:child_process';
import { pushedReleaseCommits, releaseTag } from './release-sums.mjs';

// A release-please version: semver, as release-please's Version parses it.
const VERSION = String.raw`\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?`;

const escapeRegExp = text => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

const gitIn = repoDir => (...args) => execFileSync('git', ['-C', repoDir, ...args], { encoding: 'utf8', maxBuffer: 64 << 20 });

// releaseTagsByCommit maps each commit to the tags of path's releases that
// name it, an annotated tag by the commit it peels to. Tags of other paths,
// including those below path (parse/sdk/v1.0.0 for parse), are left out.
export function releaseTagsByCommit(repoDir, path) {
  const prefix = releaseTag({ path, version: '' });
  const pattern = new RegExp(`^${escapeRegExp(prefix)}${VERSION}$`);
  const refs = gitIn(repoDir)('for-each-ref', '--format=%(refname:strip=2)%00%(objectname)%00%(*objectname)', `refs/tags/${path === '.' ? '' : `${path}/`}`);
  const byCommit = new Map();
  for (const line of refs.split('\n').filter(Boolean)) {
    const [tag, object, peeled] = line.split('\0');
    if (!pattern.test(tag)) continue;
    const commit = peeled || object;
    byCommit.set(commit, [...(byCommit.get(commit) ?? []), tag]);
  }
  return byCommit;
}

// publication returns what a push's run publishes of path: tag, the release
// tagged at after ('' for none), and refused, the {tag, commit} of each
// release tagged at a release commit the push brought before after, oldest
// first. The clone needs the push's history and the tags release-please
// created; a shallow one fetches both (pushedReleaseCommits).
export function publication(repoDir, { path, remote = 'origin', before, after }) {
  const commits = pushedReleaseCommits(repoDir, { remote, before, after });
  const head = gitIn(repoDir)('rev-parse', '--verify', `${after}^{commit}`).trim();
  const tags = releaseTagsByCommit(repoDir, path);
  const tagAt = commit => {
    const found = tags.get(commit) ?? [];
    if (found.length > 1) throw new Error(`${commit} is tagged ${found.join(' and ')}: a release commit releases one version of ${path}`);
    return found[0];
  };
  const refused = commits
    .filter(commit => commit !== head)
    .flatMap(commit => {
      const tag = tagAt(commit);
      return tag === undefined ? [] : [{ tag, commit }];
    });
  return { head, tag: tagAt(head) ?? '', refused };
}

// refusal says why a refused release is not published and how to publish
// it: CI on its tag, then a dispatch of the workflow at the tag, whose run's
// commit is the release's. published is the tag the run publishes instead,
// if any: npm's latest dist-tag then moves back to the refused release.
export function refusal({ tag, commit }, { repository, head, published }) {
  const later = published === '' ? '' : `; publishing it after ${published}, which this run publishes, moves npm's latest dist-tag back to it`;
  return `${tag} is not published: npm provenance attests a run's own commit, and this push brought ${commit} before its head ${head}, so no run publishes it. `
    + `Check it with gh workflow run ci.yml -R ${repository} --ref ${tag}, then publish it with gh workflow run release-please.yml -R ${repository} --ref ${tag} -f tag=${tag} -f publish=true${later}`;
}
