import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import { GitHub, setLogger } from 'release-please';
import { FileNotFoundError } from 'release-please/build/src/errors/index.js';
import { mergeUpdates } from 'release-please/build/src/updaters/composite.js';
import { TagName } from 'release-please/build/src/util/tag-name.js';
import { Version } from 'release-please/build/src/version.js';
import { parseGoMod, parseGoWork } from './gomod.mjs';
import { runnerManifest } from './manifest.mjs';

const quiet = { debug() {}, info() {}, warn() {}, error() {}, trace() {} };
setLogger(quiet);

const root = new URL('../../', import.meta.url);
const tree = path => (fs.existsSync(new URL(path, root)) ? fs.readFileSync(new URL(path, root), 'utf8') : undefined);
const config = JSON.parse(tree('release-please-config.json'));
const released = JSON.parse(tree('.release-please-manifest.json'));

const RELEASE_SHA = 'a'.repeat(40);
const RELEASE_PR = { headBranchName: 'release-please--branches--main', baseBranchName: 'main', number: 1, title: 'chore: release main', body: '', labels: ['autorelease: tagged'], files: [] };

// release-please's GitHub over the working tree as main: each configured
// path but those of unreleased released at its manifest version from
// RELEASE_SHA, the last release PR's merge, and commits (newest first)
// since. Its buildChangeSet is release-please's own; updatePullRequest
// records the pull requests it would update.
function repository(manifest, commits, unreleased) {
  const updated = [];
  const github = Object.assign(Object.create(GitHub.prototype), {
    repository: { owner: 'o', repo: 'r', defaultBranch: 'main' },
    logger: quiet,
    updated,
    async getFileContentsOnBranch(path, branch) {
      assert.equal(branch, 'main');
      const text = tree(path);
      if (text === undefined) throw new FileNotFoundError(path);
      return { sha: 'sha', content: Buffer.from(text).toString('base64'), parsedContent: text, mode: '100644' };
    },
    async *releaseIterator() {
      const strategies = await manifest().getStrategiesByPath();
      for (const [path, version] of Object.entries(released)) {
        if (unreleased.includes(path)) continue;
        const tag = new TagName(Version.parse(version), await strategies[path].getComponent(), config['tag-separator'], config['include-v-in-tag']);
        yield { name: tag.toString(), tagName: tag.toString(), sha: RELEASE_SHA, notes: '' };
      }
    },
    async *tagIterator() {},
    async *mergeCommitIterator() {
      yield* commits;
      yield { sha: RELEASE_SHA, message: 'chore: release main (#1)', files: ['.release-please-manifest.json'], pullRequest: RELEASE_PR };
    },
    async updatePullRequest(number, releasePullRequest) {
      updated.push({ number, title: releasePullRequest.title.toString() });
      return { ...RELEASE_PR, number };
    },
  });
  return github;
}

const history = { mergeOf: new Map(), messageOf: new Map(), branchCommits: new Map() };

async function load(commits = [], unreleased = []) {
  let loaded;
  const github = repository(() => loaded, commits, unreleased);
  const warned = [];
  loaded = await runnerManifest(github, 'main', {
    configFile: 'release-please-config.json',
    manifestFile: '.release-please-manifest.json',
    history,
    warn: type => warned.push(type),
  });
  return { manifest: loaded, github, warned };
}

// A quarry feature on the working tree, run through release-please's own
// Manifest with the runner's plugins: the linked group releases at quarry's
// next minor version in one release PR, whose go.mod files pin quarry, its
// Go client and the pgx transport at it, and whose go.work replaces each of
// those at it with the workspace's copy, so the go command checks no go.mod
// of theirs and go.work.sum gains no line. A module the manifest lists that
// has no release yet releases with the group: release-please takes its
// manifest version for its latest release, and the group's next version for
// its first tag. That holds for a module joining a released group and for
// the group's first release, when no module of it has a tag.
const GROUP = ['quarry', 'quarry/client', 'quarry/client/quarryclient', 'quarry/internal/pgxconn', 'quarry/quarrycrdb', 'quarry/quarrymem', 'quarry/quarrypgx', 'quarry/quarrysql'];
const firstReleases = [
  { name: 'every module released before', unreleased: [] },
  { name: 'quarry/quarrycrdb joining the group', unreleased: ['quarry/quarrycrdb'] },
  { name: 'the group released for the first time', unreleased: GROUP },
];
for (const { name, unreleased } of firstReleases) {
  test(`the runner builds one release PR that moves the group's pins and leaves go.work.sum alone, ${name}`, async () => {
    await releasesTheGroup(unreleased);
  });
}

async function releasesTheGroup(unreleased) {
  const { manifest, github, warned } = await load([
    { sha: 'b'.repeat(40), message: 'feat(quarry): a capability (#2)', files: ['quarry/capability.go'] },
  ], unreleased);
  assert.deepEqual(warned, [], 'the config names every plugin');

  const pullRequests = await manifest.buildPullRequests();

  assert.equal(pullRequests.length, 1);
  const [pr] = pullRequests;
  assert.equal(pr.title.toString(), 'chore: release main');
  const quarry = Version.parse(released.quarry);
  const next = `${quarry.major}.${quarry.minor + 1}.0`;
  // The release PR's releases are the tags release-please cuts once it
  // merges, each a component at its version.
  const releases = pr.body.releaseData.map(release => `${release.component} ${release.version}`).sort();
  assert.deepEqual(releases, GROUP.map(path => `${path} ${next}`));
  const changes = await github.buildChangeSet(mergeUpdates(pr.updates), 'main');
  const content = path => changes.get(path)?.content ?? tree(path);

  const manifestAfter = JSON.parse(content('.release-please-manifest.json'));
  const releasedNow = Object.keys(released).filter(path => manifestAfter[path] !== released[path]).sort();
  assert.deepEqual(releasedNow, GROUP);
  for (const path of releasedNow) assert.equal(manifestAfter[path], next, path);
  for (const path of ['quarry/internal/pgxconn', 'quarry/quarrycrdb', 'quarry/quarrymem', 'quarry/quarrypgx', 'quarry/quarrysql']) {
    assert.equal(parseGoMod(content(`${path}/go.mod`), `${path}/go.mod`).requires.get('github.com/ashtonian/pkg/quarry'), `v${next}`, path);
  }
  for (const path of ['quarry/quarrycrdb', 'quarry/quarrypgx']) {
    assert.equal(parseGoMod(content(`${path}/go.mod`), `${path}/go.mod`).requires.get('github.com/ashtonian/pkg/quarry/internal/pgxconn'), `v${next}`, path);
  }
  assert.equal(parseGoMod(content('quarry/client/quarryclient/go.mod'), 'quarry/client/quarryclient/go.mod').requires.get('github.com/ashtonian/pkg/quarry/client'), `v${next}`);
  const work = parseGoWork(content('go.work'), 'go.work');
  const replaced = work.replaces.map(r => `${r.path} ${r.version} => ${r.dir}`).sort();
  assert.deepEqual(replaced, ['quarry', 'quarry/client', 'quarry/internal/pgxconn'].map(path => `github.com/ashtonian/pkg/${path} v${next} => ./${path}`));
  assert.equal(changes.get('go.work.sum'), undefined, 'the release PR leaves go.work.sum alone');
}

// A release PR's go.work.sum lines are computed from main's go.mod files as
// it is built, and check-release-sums refuses one behind main. release-please
// pushes an open release PR again only when its notes change, unless the
// config sets always-update: a push that changes a go.mod without a release
// note (a dependency bump) would leave it behind main for good.
test('an open release PR whose notes are unchanged is rebuilt on the branch', async () => {
  const { manifest, github } = await load();
  const open = { ...RELEASE_PR, number: 7, labels: ['autorelease: pending'], body: 'the notes' };
  const candidate = { headRefName: open.headBranchName, title: { toString: () => open.title }, body: { toString: () => open.body } };

  await manifest.createOrUpdatePullRequest(candidate, [open], []);

  assert.deepEqual(github.updated, [{ number: 7, title: 'chore: release main' }]);
});
