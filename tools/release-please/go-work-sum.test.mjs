import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import { GitHub } from 'release-please';
import { FileNotFoundError } from 'release-please/build/src/errors/index.js';
import { buildPlugin } from 'release-please/build/src/factories/plugin-factory.js';
import { mergeUpdates } from 'release-please/build/src/updaters/composite.js';
import { Generic } from 'release-please/build/src/updaters/generic.js';
import { Version } from 'release-please/build/src/version.js';
import { GO_WORK_SUM, GoWorkSum, GoWorkSumPlugin, registerGoWorkSum } from './go-work-sum.mjs';
import { goModSum, parseGoMod, parseGoWork } from './gomod.mjs';

const quiet = { debug() {}, info() {}, warn() {}, error() {}, trace() {} };

// release-please's GitHub, serving the target branch's files from
// read(path), which returns undefined for a file the branch lacks. Its
// buildChangeSet is release-please's own, which writes a release pull
// request's files.
const branchOf = read => Object.assign(Object.create(GitHub.prototype), {
  repository: { owner: 'o', repo: 'r', defaultBranch: 'main' },
  logger: quiet,
  async getFileContentsOnBranch(path, branch) {
    assert.equal(branch, 'main');
    const text = read(path);
    if (text === undefined) throw new FileNotFoundError(path);
    return { sha: 'sha', content: Buffer.from(text).toString('base64'), parsedContent: text, mode: '100644' };
  },
});

// A candidate release pull request for path at version, with a Generic
// updater for each of files, as release-please builds a generic extra file's.
const candidate = (path, version, files = []) => ({
  path,
  config: { separatePullRequests: false },
  pullRequest: {
    version: Version.parse(version),
    updates: files.map(file => ({ path: file, createIfMissing: false, updater: new Generic({ version: Version.parse(version), versionsMap: new Map() }) })),
  },
});

// The files the release pull request writes, as release-please builds them
// from the candidates the plugin runs on, merged as the merge plugin merges
// them, by path.
async function releasedFiles(read, candidates) {
  const github = branchOf(read);
  const run = await new GoWorkSumPlugin(github, 'main', {}, quiet).run(candidates);
  const updates = run.flatMap(c => c.pullRequest.updates);
  assert.ok(updates.filter(u => u.path === 'go.work.sum').length <= 1, 'one go.work.sum update');
  const changes = await github.buildChangeSet(mergeUpdates(updates), 'main');
  return new Map([...changes].map(([path, change]) => [path, change.content]));
}

// The go.work.sum the release pull request writes, or undefined when it
// leaves the file alone.
const releasedSums = async (read, candidates) => (await releasedFiles(read, candidates)).get('go.work.sum');

const lines = text => text.split('\n').filter(line => line !== '');

// The 0.20.0 release (#473, a6a5b35) from the branch it was cut from
// (6e9594a): parse and its providers at 0.20.0, parse/client 0.2.0 and
// parse/client/resource 0.1.0, with the go.mod pins release-please-config.json
// moved then. After it, the go command wrote one line to go.work.sum, for
// parse@v0.20.0's go.mod, which 919efdb records with sum.golang.org's
// checksum. testdata/release-0.20.0 holds the files the release read
// (before) and those it and that build wrote (after).
const fixture = new URL('testdata/release-0.20.0/', import.meta.url);
const fixtureFile = side => path => {
  const file = new URL(`${side}/${path}.txt`, fixture);
  return fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : undefined;
};
const before = fixtureFile('before');
const after = fixtureFile('after');
const release020 = () => [
  candidate('parse', '0.20.0', ['parse/examples/server/go.mod']),
  candidate('parse/parsepgx', '0.20.0', ['parse/parsepgx/go.mod']),
  candidate('parse/parsesql', '0.20.0', ['parse/parsesql/go.mod']),
  candidate('parse/parsememory', '0.20.0', ['parse/parsememory/go.mod']),
  candidate('parse/client', '0.2.0'),
  candidate('parse/client/resource', '0.1.0'),
];

test("parse@v0.20.0's go.mod checksum is sum.golang.org's", () => {
  assert.equal(`github.com/ashtonian/pkg/parse v0.20.0/go.mod ${goModSum(before('parse/go.mod'))}`,
    'github.com/ashtonian/pkg/parse v0.20.0/go.mod h1:aZ74MWQXmzfBUn0fAR/AuSOz1eAG7799jlE8CMC4hFM=');
});

test('the 0.20.0 release pull request leaves go.work.sum as the go command wrote it after the release', async () => {
  const written = await releasedFiles(before, release020());
  assert.deepEqual([...written.keys()].sort(),
    ['go.work.sum', 'parse/examples/server/go.mod', 'parse/parsememory/go.mod', 'parse/parsepgx/go.mod', 'parse/parsesql/go.mod']);
  // The simulated pull request's go.mod files are the release's.
  for (const [path, content] of written) assert.equal(content, after(path), path);
});

// Every module in release-please-config.json released at its next minor
// version from the working tree. The workspace's go.mod files pin quarry,
// its Go client and the pgx transport at the group's version, and go.work
// replaces each of them at that version with the workspace's copy, so the
// go command checks no go.mod of theirs; the example server, which pins
// them too, is outside the workspace, and nothing in the workspace requires
// the other modules at a version release-please writes. The release adds no
// line to go.work.sum.
test('a release of every module leaves go.work.sum alone', async () => {
  const root = new URL('../../', import.meta.url);
  const tree = path => (fs.existsSync(new URL(path, root)) ? fs.readFileSync(new URL(path, root), 'utf8') : undefined);
  const config = JSON.parse(tree('release-please-config.json'));
  const manifest = JSON.parse(tree('.release-please-manifest.json'));
  // A path with a leading slash is the repository root's, as release-please
  // reads it; any other is the package's.
  const candidates = Object.entries(config.packages).map(([dir, pkg]) => {
    const current = Version.parse(manifest[dir]);
    const files = (pkg['extra-files'] ?? []).filter(file => file.type === 'generic')
      .map(file => (file.path.startsWith('/') ? file.path.replace(/^\/+/, '') : `${dir}/${file.path}`));
    return candidate(dir, `${current.major}.${current.minor + 1}.0`, files);
  });

  const next = Version.parse(manifest.quarry);
  const version = `v${next.major}.${next.minor + 1}.0`;

  const written = await releasedFiles(tree, candidates);

  const work = parseGoWork(written.get('go.work'), 'go.work');
  assert.deepEqual(work.replaces.map(r => `${r.path} ${r.version}`).sort(),
    ['quarry', 'quarry/client', 'quarry/internal/pgxconn'].map(path => `github.com/ashtonian/pkg/${path} ${version}`));
  assert.equal(parseGoMod(written.get('quarry/quarrypgx/go.mod'), 'quarry/quarrypgx/go.mod').requires.get('github.com/ashtonian/pkg/quarry'), version);
  assert.equal(written.get('go.work.sum'), undefined);
});

const workspace = {
  'go.work': 'go 1.27.0\n\nuse (\n\t./a // the released module\n\t./b\n\t./c\n)\n',
  'go.work.sum': 'example.com/z v1.0.0/go.mod h1:Z=\nexample.com/a v0.1.0/go.mod h1:old=\n',
  'a/go.mod': 'module example.com/a\n\ngo 1.27.0\n\nrequire example.com/z v1.0.0\n',
  'b/go.mod': 'module example.com/b\n\nrequire (\n\texample.com/a v0.1.0 // x-release-please-version\n)\n',
  'c/go.mod': 'module example.com/c\n',
  'outside/go.mod': 'module example.com/outside\n\nrequire example.com/c v0.3.0 // x-release-please-version\n',
};
const served = files => path => files[path];

test("a released module's checksum is of its go.mod as the release pull request leaves it", async () => {
  const files = { ...workspace, 'a/go.mod': `${workspace['a/go.mod']}// version: v0.1.0 // x-release-please-version\n` };
  // b releases with a at one version, which b's go.mod pins, as the
  // provider modules pin quarry's.
  const written = await releasedSums(served(files), [
    candidate('a', '0.2.0', ['a/go.mod']),
    candidate('b', '0.2.0', ['b/go.mod']),
  ]);
  const released = new Generic({ version: Version.parse('0.2.0'), versionsMap: new Map() }).updateContent(files['a/go.mod']);
  assert.notEqual(released, files['a/go.mod']);
  assert.equal(written,
    `example.com/a v0.1.0/go.mod h1:old=\nexample.com/a v0.2.0/go.mod ${goModSum(released)}\nexample.com/z v1.0.0/go.mod h1:Z=\n`);
});

test('a module required only outside the workspace, or not at all, adds no line', async () => {
  // c is released at the version outside/go.mod moves to, but outside is not
  // in the workspace; nothing requires b.
  const written = await releasedSums(served(workspace), [
    candidate('b', '0.5.0'),
    candidate('c', '0.3.0', ['outside/go.mod']),
  ]);
  assert.equal(written, undefined);
});

test('a repository without go.work gets no go.work.sum', async () => {
  const { 'go.work': _, 'go.work.sum': __, ...files } = workspace;
  assert.equal(await releasedSums(served(files), [candidate('a', '0.2.0'), candidate('b', '0.2.0', ['b/go.mod'])]), undefined);
});

test('the update replaces a line for the same version and keeps the rest', () => {
  const updater = new GoWorkSum([{ path: 'example.com/a', version: 'v0.1.0/go.mod', sum: 'h1:new=' }]);
  assert.equal(updater.updateContent(workspace['go.work.sum']), 'example.com/a v0.1.0/go.mod h1:new=\nexample.com/z v1.0.0/go.mod h1:Z=\n');
  assert.equal(updater.updateContent(undefined), 'example.com/a v0.1.0/go.mod h1:new=\n');
  const held = new GoWorkSum([{ path: 'example.com/a', version: 'v0.1.0/go.mod', sum: 'h1:old=', heldIn: 'b/go.sum' }]);
  assert.equal(held.updateContent(workspace['go.work.sum']), 'example.com/z v1.0.0/go.mod h1:Z=\n');
});

test("a version a workspace module's go.sum holds gets no line, as the go command writes none", async () => {
  const sum = goModSum(workspace['a/go.mod']);
  const releasing = () => [candidate('a', '0.2.0'), candidate('b', '0.2.0', ['b/go.mod'])];
  const files = { ...workspace, 'b/go.sum': `example.com/a v0.2.0/go.mod ${sum}\n` };
  assert.equal(await releasedSums(served(files), releasing()), workspace['go.work.sum'].split('\n').filter(Boolean).sort().join('\n') + '\n');
  const stale = { ...files, 'go.work.sum': `${workspace['go.work.sum']}example.com/a v0.2.0/go.mod ${sum}\n` };
  assert.equal(await releasedSums(served(stale), releasing()), 'example.com/a v0.1.0/go.mod h1:old=\nexample.com/z v1.0.0/go.mod h1:Z=\n');
});

test('releases in separate pull requests are refused', async () => {
  const separate = { ...candidate('a', '0.2.0'), config: { separatePullRequests: true } };
  await assert.rejects(releasedSums(served(workspace), [separate]), /go-work-sum: a release in separate pull requests; the plugin needs one release pull request/);
});

test('a config naming go-work-sum builds the plugin', () => {
  registerGoWorkSum();
  const built = buildPlugin({ type: GO_WORK_SUM, github: branchOf(() => undefined), targetBranch: 'main', repositoryConfig: {}, manifestPath: '.release-please-manifest.json' });
  assert.ok(built instanceof GoWorkSumPlugin);
});
