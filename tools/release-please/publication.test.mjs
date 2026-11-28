import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { publication, refusal, releaseTagsByCommit } from './publication.mjs';

const CLI = fileURLToPath(new URL('select-publication.mjs', import.meta.url));
const REPOSITORY = 'owner/repo';
const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_SYSTEM: '/dev/null', GITHUB_ACTIONS: '', GITHUB_OUTPUT: '', GITHUB_REPOSITORY: '' };

// main with a remote: each release commit changes the manifest and is tagged
// as release-please tags it, <path>/v<version>, and a push is the range of
// main's commits from one commit to another.
function scratch(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'publication-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const gitAt = repo => (...args) => execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.com', ...args], { encoding: 'utf8', env }).trim();
  const work = path.join(dir, 'work');
  fs.mkdirSync(work);
  const git = gitAt(work);
  git('init', '-q', '-b', 'main');
  let versions = { parse: '0.1.0', core: '0.1.0' };
  const commit = (message, files = {}) => {
    for (const [name, content] of Object.entries(files)) {
      fs.writeFileSync(path.join(work, name), content);
      git('add', name);
    }
    git('commit', '-q', '--allow-empty', '-m', message);
    return git('rev-parse', 'HEAD');
  };
  // A release commit of the versions given, tagged as release-please tags it.
  const release = (released, { tag = true } = {}) => {
    versions = { ...versions, ...released };
    const sha = commit('chore: release main', { '.release-please-manifest.json': `${JSON.stringify(versions)}\n` });
    if (tag) for (const [where, version] of Object.entries(released)) git('tag', `${where}/v${version}`, sha);
    return sha;
  };
  const base = commit('feat: first', { '.release-please-manifest.json': `${JSON.stringify(versions)}\n` });
  const remote = path.join(dir, 'remote.git');
  gitAt(dir)('init', '-q', '--bare', '-b', 'main', remote);
  git('remote', 'add', 'origin', remote);
  const push = () => {
    git('push', '-q', 'origin', 'main', '--tags');
    return git('rev-parse', 'HEAD');
  };
  const clone = (...flags) => {
    const into = fs.mkdtempSync(path.join(dir, 'clone-'));
    gitAt(dir)('clone', '-q', ...flags, `file://${remote}`, into);
    return into;
  };
  const cli = (repo, ...args) => {
    const output = path.join(dir, `output-${Math.random().toString(36).slice(2)}`);
    fs.writeFileSync(output, '');
    const run = spawnSync('node', [CLI, '--checkout', repo, ...args], { encoding: 'utf8', env: { ...env, GITHUB_OUTPUT: output, GITHUB_REPOSITORY: REPOSITORY } });
    return { ...run, outputs: readOutputs(fs.readFileSync(output, 'utf8')) };
  };
  return { git, work, base, commit, release, push, clone, cli };
}

// The step outputs a GITHUB_OUTPUT file holds, as the runner reads them.
function readOutputs(text) {
  const outputs = {};
  const lines = text.split('\n');
  for (let i = 0; i < lines.length; i++) {
    const match = /^([^<]+)<<(.+)$/.exec(lines[i]);
    if (!match) continue;
    const end = lines.indexOf(match[2], i + 1);
    outputs[match[1]] = lines.slice(i + 1, end).join('\n');
    i = end;
  }
  return outputs;
}

test("a push's run publishes the release tagged at its head", t => {
  const { work, base, release } = scratch(t);
  const head = release({ parse: '0.2.0', core: '0.2.0' });
  assert.deepEqual(publication(work, { path: 'parse', before: base, after: head }), { head, tag: 'parse/v0.2.0', refused: [] });
});

test('two release commits pushed together publish the head\'s and refuse the earlier one', t => {
  const { work, base, release } = scratch(t);
  const first = release({ parse: '0.2.0' });
  const head = release({ parse: '0.3.0' });
  assert.deepEqual(publication(work, { path: 'parse', before: base, after: head }), { head, tag: 'parse/v0.3.0', refused: [{ tag: 'parse/v0.2.0', commit: first }] });
});

test('a release commit pushed with a later commit has no run of its own and is refused', t => {
  const { work, base, release, commit } = scratch(t);
  const tagged = release({ parse: '0.2.0' });
  const head = commit('feat(parse): next');
  assert.deepEqual(publication(work, { path: 'parse', before: base, after: head }), { head, tag: '', refused: [{ tag: 'parse/v0.2.0', commit: tagged }] });
  // Its own push's run publishes it; the later push's has nothing.
  assert.deepEqual(publication(work, { path: 'parse', before: base, after: tagged }), { head: tagged, tag: 'parse/v0.2.0', refused: [] });
  assert.deepEqual(publication(work, { path: 'parse', before: tagged, after: head }), { head, tag: '', refused: [] });
});

test('releases of other paths, and of paths below it, are not the path\'s', t => {
  const { git, work, base, release } = scratch(t);
  const core = release({ core: '0.2.0' });
  assert.deepEqual(publication(work, { path: 'parse', before: base, after: core }), { head: core, tag: '', refused: [] });
  git('tag', 'parse/sdk/v1.0.0', core);
  git('tag', 'parse/validate/v1.0.0', core);
  git('tag', 'parse/v1.0', core);
  git('tag', 'parse/v1.0.0-rc.1x/y', core);
  assert.deepEqual(publication(work, { path: 'parse', before: base, after: core }).tag, '');
  assert.deepEqual([...releaseTagsByCommit(work, 'parse/sdk')], [[core, ['parse/sdk/v1.0.0']]]);
});

test('an annotated tag counts at the commit it names, and a prerelease is a release', t => {
  const { git, work, base, release } = scratch(t);
  const head = release({ parse: '0.2.0-rc.1' }, { tag: false });
  git('tag', '-a', '-m', 'release', 'parse/v0.2.0-rc.1', head);
  assert.equal(publication(work, { path: 'parse', before: base, after: head }).tag, 'parse/v0.2.0-rc.1');
});

test('a release commit tagged twice for one path is refused outright', t => {
  const { git, work, base, release } = scratch(t);
  const head = release({ parse: '0.2.0' });
  git('tag', 'parse/v0.2.1', head);
  assert.throws(() => publication(work, { path: 'parse', before: base, after: head }), new RegExp(`^Error: ${head} is tagged parse/v0\\.2\\.0 and parse/v0\\.2\\.1: a release commit releases one version of parse$`));
});

test('the refusal names the runs that check and publish the release from its tag', () => {
  const at = { tag: 'parse/v0.2.0', commit: 'a'.repeat(40) };
  const head = 'b'.repeat(40);
  const checks = `Check it with gh workflow run ci.yml -R ${REPOSITORY} --ref parse/v0.2.0, then publish it with gh workflow run release-please.yml -R ${REPOSITORY} --ref parse/v0.2.0 -f tag=parse/v0.2.0 -f publish=true`;
  assert.equal(
    refusal(at, { repository: REPOSITORY, head, published: '' }),
    `parse/v0.2.0 is not published: npm provenance attests a run's own commit, and this push brought ${at.commit} before its head ${head}, so no run publishes it. ${checks}`,
  );
  assert.ok(refusal(at, { repository: REPOSITORY, head, published: 'parse/v0.3.0' })
    .endsWith(`${checks}; publishing it after parse/v0.3.0, which this run publishes, moves npm's latest dist-tag back to it`));
});

test('the command writes the selection as step outputs, from a shallow clone too', t => {
  const { base, commit, release, push, clone, cli } = scratch(t);
  push();
  const first = release({ parse: '0.2.0' });
  const head = release({ parse: '0.3.0' });
  push();
  const run = cli(clone('--depth=1', '--no-tags'), '--path', 'parse', '--pushed', `${base}..${head}`);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.outputs.tag, 'parse/v0.3.0');
  assert.equal(run.outputs.refusals, refusal({ tag: 'parse/v0.2.0', commit: first }, { repository: REPOSITORY, head, published: 'parse/v0.3.0' }));
  assert.equal(run.stdout, `parse: ${head} is tagged parse/v0.3.0; publish follows the push's ci\n`
    + `parse: parse/v0.2.0, tagged at ${first} before the push's head, has no run of its own; unpublished fails naming it\n`);

  const later = commit('feat(parse): next');
  push();
  const none = cli(clone(), '--path', 'parse', '--pushed', `${head}..${later}`);
  assert.equal(none.status, 0, none.stdout + none.stderr);
  assert.deepEqual(none.outputs, { tag: '', refusals: '' });
  assert.equal(none.stdout, `parse: no release is tagged at ${later}; nothing to publish\n`);
});

test('the command refuses incomplete arguments and a push outside the history', t => {
  const { base, push, clone, cli } = scratch(t);
  push();
  const repo = clone();
  const cases = [
    [['--pushed', `${base}..${base}`], /^select-publication failed: give --path <release path> and --pushed <before>\.\.<after>\n$/],
    [['--path', 'parse'], /give --path <release path> and --pushed/],
    [['--path', 'parse', '--pushed', 'a..--output=x'], /--pushed takes <before>\.\.<after>/],
    [['--path', 'parse', '--pushed', `${'0'.repeat(40)}..${base}`], new RegExp(`^select-publication failed: the push's before commit ${'0'.repeat(40)} is not in the history; publish each parse release the push brought from its tag`)],
  ];
  for (const [args, message] of cases) {
    const run = cli(repo, ...args);
    assert.equal(run.status, 2, args.join(' '));
    assert.match(run.stderr, message, args.join(' '));
    assert.deepEqual(run.outputs, {}, args.join(' '));
  }
  const unnamed = spawnSync('node', [CLI, '--checkout', repo, '--path', 'parse', '--pushed', `${base}..${base}`], { encoding: 'utf8', env });
  assert.equal(unnamed.status, 2);
  assert.match(unnamed.stderr, /give --repo owner\/name, or run under GitHub Actions/);
});

// The sdk-release job installs no dependency: the command runs from the
// tool's files with Node.js and git alone.
test('the selection needs no installed dependency', t => {
  const { work, base, release } = scratch(t);
  const head = release({ parse: '0.2.0' });
  const tool = fs.mkdtempSync(path.join(os.tmpdir(), 'publication-tool-'));
  t.after(() => fs.rmSync(tool, { recursive: true, force: true }));
  const here = path.dirname(CLI);
  for (const file of fs.readdirSync(here)) {
    if (file.endsWith('.mjs') && !file.endsWith('.test.mjs')) fs.copyFileSync(path.join(here, file), path.join(tool, file));
  }
  const run = spawnSync('node', [path.join(tool, 'select-publication.mjs'), '--checkout', work, '--repo', REPOSITORY, '--path', 'parse', '--pushed', `${base}..${head}`], { encoding: 'utf8', env });
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal(run.stdout, `parse: ${head} is tagged parse/v0.2.0; publish follows the push's ci\n`);
});
