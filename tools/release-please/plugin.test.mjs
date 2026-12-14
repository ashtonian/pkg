import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import test from 'node:test';
import { parseConventionalCommits } from 'release-please/build/src/commit.js';
import { DefaultChangelogNotes } from 'release-please/build/src/changelog-notes/default.js';
import { buildPlugin } from 'release-please/build/src/factories/plugin-factory.js';
import { buildStrategy } from 'release-please/build/src/factory.js';
import { LinkedVersions } from 'release-please/build/src/plugins/linked-versions.js';
import { TagName } from 'release-please/build/src/util/tag-name.js';
import { Version } from 'release-please/build/src/version.js';
import { GO_WORK_SUM, GoWorkSumPlugin } from './go-work-sum.mjs';
import { FIRST_PARENT, FirstParentLinkedVersions, FirstParentPlugin, registerFirstParent, runnerPlugins } from './plugin.mjs';

const github = { repository: { owner: 'o', repo: 'r', defaultBranch: 'main' } };
const quiet = { debug() {}, info() {}, warn() {}, error() {}, trace() {} };

function plugin(history, repositoryConfig = { quarry: {} }) {
  registerFirstParent(history);
  return buildPlugin({ type: FIRST_PARENT, github, targetBranch: 'main', repositoryConfig, manifestPath: '.release-please-manifest.json' });
}

// The commits as release-please hands them to processCommits: raw messages
// through its own parser.
const parsed = raw => parseConventionalCommits(raw.map(([sha, message]) => ({ sha, message, files: [] })), quiet);

// release-please builds the config's plugins through its factory; this is the
// path a release-please upgrade that moves the plugin API would break.
test('a config naming first-parent builds the plugin over the history', () => {
  const built = plugin({ mergeOf: new Map(), messageOf: new Map() });
  assert.ok(built instanceof FirstParentPlugin);
});

test('the commits it keeps carry breaking notes escaped for Markdown', () => {
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', 'feat(quarry)!: keys (#361)']]) };
  const commits = parsed([
    ['m1', 'feat(quarry)!: keys (#361)'],
    ['b1', 'feat(quarry)!: list keys\n\nBREAKING CHANGE: include=<key> is E2083.'],
  ]);

  const kept = plugin(history).processCommits(commits);

  assert.deepEqual(kept.flatMap(c => c.notes.map(n => n.text)), ['include=&lt;key&gt; is E2083.']);
});

test("release-please's own parse of a merge with trailers folds the branch into its header", () => {
  const subject = 'fix(quarry): tidy reader (#260)';
  const message = `${subject}\n\nCo-authored-by: Pat <pat@example.com>`;
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', message]]) };
  const commits = parsed([
    ['m1', message],
    ['b1', 'feat(quarry)!: add Stream\n\nBREAKING CHANGE: Reader is gone.\n\nCloses #5'],
  ]);

  const kept = plugin(history).processCommits(commits);

  const header = kept.find(c => c.message === subject);
  assert.equal(header.type, 'feat');
  assert.equal(header.breaking, true);
  assert.deepEqual(header.notes.filter(n => n.title === 'BREAKING CHANGE').map(n => n.text), ['Reader is gone.']);
  assert.deepEqual(header.references.map(r => r.issue), ['5']);
  assert.ok(kept.every(c => c.sha === 'm1'), 'the branch commit is gone');
  for (const trailer of kept.filter(c => c !== header)) {
    assert.equal(trailer.breaking, false, `${trailer.message} takes nothing`);
  }
});

// The parser collapses the whitespace in a header, so the merge's entry is
// found by the header it makes of the subject, not by the subject's text.
test("a merge subject the parser respaces still finds its entry", () => {
  const subject = 'fix(quarry):  tidy reader (#260)';
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', subject]]) };
  const commits = parsed([['m1', subject], ['b1', 'feat(quarry): add Stream']]);

  const kept = plugin(history).processCommits(commits);

  assert.deepEqual(kept.map(c => [c.sha, c.type]), [['m1', 'feat']]);
});

test('a raised type warns once a run, however many paths the merge reaches', async () => {
  const warnings = [];
  const logger = { ...quiet, warn: message => warnings.push(message) };
  const subject = 'fix(quarry): tidy reader (#260)';
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', subject]]) };
  const built = new FirstParentPlugin(github, 'main', { quarry: {}, 'quarry/sdk': {} }, history, logger);
  const raw = [{ sha: 'm1', message: subject, files: [] }, { sha: 'b1', message: 'feat(quarry): add Stream', files: [] }];
  await built.preconfigure({}, { quarry: raw, 'quarry/sdk': raw }, {});

  for (let path = 0; path < 2; path++) built.processCommits(parsed([['m1', subject], ['b1', 'feat(quarry): add Stream']]));

  assert.equal(warnings.length, 1);
  assert.match(warnings[0], /counts as feat/);
});

// quarry/client was split out of quarry: what changed it before the split
// shipped in quarry's releases.
test('a release path lists nothing from before it joined the config', async () => {
  const history = {
    mergeOf: new Map([['b0', 'm0'], ['b2', 'm2']]),
    messageOf: new Map([['m0', 'feat(quarry)!: wire (#1)'], ['m2', 'feat(quarry/client)!: its own module (#3)']]),
    positionOf: new Map([['m0', 0], ['c1', 1], ['m2', 2]]),
    startOf: new Map([['quarry', 'm0'], ['quarry/client', 'm2']]),
  };
  const built = new FirstParentPlugin(github, 'main', { quarry: {}, 'quarry/client': {} }, history, quiet);
  const old = [['m0', 'feat(quarry)!: wire (#1)'], ['b0', 'feat(quarry)!: wire\n\nBREAKING CHANGE: the old wire.'], ['c1', 'fix(quarry/client): direct push']];
  const split = [['m2', 'feat(quarry/client)!: its own module (#3)'], ['b2', 'feat(quarry/client)!: split\n\nBREAKING CHANGE: a module now.']];
  const newer = [['n1', 'fix(quarry/client): after the history read']];
  const raw = list => list.map(([sha, message]) => ({ sha, message, files: [] }));
  await built.preconfigure({}, { quarry: raw(old), 'quarry/client': raw([...newer, ...split, ...old]) }, {});

  const client = built.processCommits(parsed([...newer, ...split, ...old]));
  const parse = built.processCommits(parsed(old));

  assert.deepEqual(client.map(c => c.sha), ['n1', 'm2']);
  assert.deepEqual(client.find(c => c.sha === 'm2').notes.map(n => n.text), ['a module now.']);
  assert.deepEqual(parse.map(c => c.sha), ['m0', 'c1'], 'a path from its start keeps everything since');
});

test('paths sharing a parse keep what the earliest start keeps, and a path with no start keeps all', async () => {
  const history = {
    mergeOf: new Map(),
    messageOf: new Map(),
    positionOf: new Map([['c0', 0], ['c1', 1]]),
    startOf: new Map([['a', 'c0'], ['a/b', 'c1']]),
  };
  const commits = [['c1', 'fix(a): second'], ['c0', 'fix(a): first']];
  const raw = commits.map(([sha, message]) => ({ sha, message, files: [] }));
  const shared = new FirstParentPlugin(github, 'main', { a: {}, 'a/b': {} }, history, quiet);
  await shared.preconfigure({}, { a: raw, 'a/b': raw }, {});
  const unknown = new FirstParentPlugin(github, 'main', { c: {} }, history, quiet);
  await unknown.preconfigure({}, { c: raw }, {});

  assert.deepEqual(shared.processCommits(parsed(commits)).map(c => c.sha), ['c1', 'c0']);
  assert.deepEqual(unknown.processCommits(parsed(commits)).map(c => c.sha), ['c1', 'c0']);
});

// release-please keeps a header's trailing space when a body follows; the
// subject parsed alone loses it.
test('a merge subject with trailing space and a trailer finds its entry', () => {
  const message = 'fix(quarry): tidy reader (#260) \n\nCo-authored-by: P <p@example.com>';
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', message]]) };

  const kept = plugin(history).processCommits(parsed([['m1', message], ['b1', 'feat(quarry): add Stream']]));

  assert.ok(kept.every(c => c.sha === 'm1'), 'the branch commit is gone');
  assert.equal(kept.find(c => c.message.startsWith('fix(quarry)')).type, 'feat');
});

// A body line whose first word runs into an unclosed "(" fails the parser;
// release-please then indents that line by a space and parses again, so the
// merge has its entry.
test('a merge whose body release-please indents finds its entry', () => {
  const message = 'fix(quarry): tidy reader (#260)\n\nCloses #5\nfoo(';
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', message]]) };
  assert.deepEqual(parsed([['m1', message]]).map(c => c.message), ['fix(quarry): tidy reader (#260)'], "release-please's own parse");

  const kept = plugin(history).processCommits(parsed([['m1', message], ['b1', 'feat(quarry): add Stream']]));

  assert.deepEqual(kept.map(c => [c.sha, c.type]), [['m1', 'feat']]);
});

// The subject alone parses, but the whole message, which release-please
// parses, does not: release-please indents no line whose first word holds a
// Unicode space the parser reads as part of the word, an ideographic space
// here. It lists no entry for the merge, which must not read as its change
// missing this path.
test("a merge whose whole message release-please can't parse keeps its branch commits", () => {
  const message = 'fix(quarry): tidy reader (#260)\n\nCloses #5\nsee\u3000foo(';
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', message]]) };
  assert.deepEqual(parsed([['m1', message]]), [], "release-please's own parse");

  const kept = plugin(history).processCommits(parsed([['m1', message], ['b1', 'feat(quarry): add Stream']]));

  assert.deepEqual(kept.map(c => c.sha), ['b1']);
});

test('a merge subject the parser adds a space to still finds its entry', () => {
  const subject = 'feat(quarry):add Stream (#9)';
  const history = { mergeOf: new Map([['b1', 'm1'], ['b2', 'm1']]), messageOf: new Map([['m1', subject]]) };
  const commits = parsed([['m1', subject], ['b1', 'feat(quarry): add Stream'], ['b2', 'fix(quarry): tidy']]);

  assert.deepEqual(plugin(history).processCommits(commits).map(c => c.sha), ['m1']);
});

// GitHub's default merge message puts the pull request's title under its
// first line; release-please lists that title as the merge's entry.
test("GitHub's default merge message counts as the pull request's title", () => {
  const message = 'Merge pull request #9 from a/b\n\nfeat(quarry): add Stream\n\nCo-authored-by: P <p@example.com>';
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', message]]) };
  const commits = parsed([['m1', message], ['b1', 'fix(quarry): add Stream']]);

  const kept = plugin(history).processCommits(commits);

  assert.ok(kept.every(c => c.sha === 'm1'), 'the branch commit is gone');
});

// release-please lists nothing for a breaking title under GitHub's subject
// (#381's merge, 55aac64, is one).
test("a breaking title under GitHub's default merge subject is the merge's entry where its change reaches", async () => {
  const message = 'Merge pull request #381 from a/b\n\nfeat(quarry)!: quarry/client becomes its own module';
  assert.deepEqual(parseConventionalCommits([{ sha: 'm1', message, files: [] }], quiet), [], "release-please's own parse");
  const branch = [
    ['b1', 'feat(quarry)!: decode answers', ['quarry/client/decode.go']],
    ['b2', 'docs(httpx): link the quarry client', ['httpx/README.md']],
  ];
  const history = landedBatch(message, branch);
  const kept = await runPaths(history, {
    quarry: [{ sha: 'm1', message, files: ['quarry/client/decode.go'] }, { sha: 'b1', message: branch[0][1], files: branch[0][2] }],
    httpx: [{ sha: 'm1', message, files: ['httpx/README.md'] }, { sha: 'b2', message: branch[1][1], files: branch[1][2] }],
    gowalker: [],
  });

  assert.deepEqual(kept.quarry.map(c => [c.sha, c.type, c.breaking]), [['m1', 'feat', true]], 'the title, as the one entry');
  assert.match(await notes(kept.quarry), /BREAKING CHANGES[\s\S]*quarry\/client becomes its own module/);
  assert.deepEqual(kept.httpx.map(c => [c.sha, c.type, c.breaking]), [['m1', 'docs', false]], 'the branch decides a complete path');
  assert.deepEqual(kept.gowalker, [], 'a path the change misses lists nothing');
});

// A path whose only listed commit is the merge, its branch commits older than
// the path's last release, parses to nothing before the title is read: as
// does a path with no commits at all.
test("a breaking title under GitHub's subject is the entry of a path that lists only the merge", async () => {
  const message = 'Merge pull request #9 from a/b\n\nfeat(quarry)!: stream rows';
  const branch = [['b1', 'fix(quarry): close the rows', ['quarry/list.go']]];
  const kept = await runPaths(landedBatch(message, branch), {
    quarry: [{ sha: 'm1', message, files: ['quarry/list.go'] }],
    gowalker: [],
  });

  assert.deepEqual(kept.quarry.map(c => [c.sha, c.type, c.breaking]), [['m1', 'feat', true]]);
  assert.deepEqual(kept.gowalker, []);
});

// preconfigure hands release-please a titled merge's title in place of its
// message, which holds only while the manifest parses each path's commits
// from the object it passed to preconfigure, after every plugin's.
test("release-please parses each path's commits after preconfigure, from the object preconfigure got", () => {
  const source = readFileSync(createRequire(import.meta.url).resolve('release-please/build/src/manifest.js'), 'utf8');
  const configured = source.indexOf('plugin.preconfigure(strategies, commitsPerPath');
  const parsedAfter = source.indexOf('parseConventionalCommits)(commitsPerPath[path]', configured);
  assert.ok(configured > 0 && parsedAfter > configured, 'the manifest no longer parses commitsPerPath after preconfigure');
});

test("GitHub's default merge subject over a body that is no single conventional title keeps the branch commits", async () => {
  const message = 'Merge pull request #9 from a/b\n\nfeat(quarry)!: add Stream\nand a second line';
  const branch = [['b1', 'feat(quarry): add Stream', ['quarry/stream.go']]];
  const kept = await runPaths(landedBatch(message, branch), { quarry: raw(message, branch, ['b1']) });

  assert.deepEqual(kept.quarry.map(c => c.sha), ['b1']);
});

test("a merge whose subject release-please can't parse keeps its branch commits", () => {
  const history = { mergeOf: new Map([['b1', 'm1']]), messageOf: new Map([['m1', 'Merge pull request #1 from a/b']]) };
  const commits = parsed([['b1', 'feat(quarry): accept POST lists']]);

  assert.deepEqual(plugin(history).processCommits(commits).map(c => c.sha), ['b1']);
});

test('release paths with different changelog-sections are refused', () => {
  const history = { mergeOf: new Map(), messageOf: new Map() };
  assert.throws(
    () => plugin(history, { quarry: {}, config: { changelogSections: [{ type: 'feat', section: 'Features' }] } }),
    /set different changelog-sections/,
  );
  assert.ok(plugin(history, { quarry: {}, config: {} }) instanceof FirstParentPlugin, 'paths that all use the defaults agree');
  const same = [{ type: 'feat', section: 'Features' }];
  const reordered = [{ section: 'Features', type: 'feat', hidden: false }];
  assert.ok(plugin(history, { quarry: { changelogSections: same }, config: { changelogSections: reordered } }) instanceof FirstParentPlugin, 'the same sections written differently agree');
});

// landedBatch is a history with one merge, m1, of subject over branch: each
// [sha, message, files] a non-merge commit it brought in.
function landedBatch(subject, branch) {
  return {
    mergeOf: new Map(branch.map(([sha]) => [sha, 'm1'])),
    messageOf: new Map([['m1', subject]]),
    branchCommits: new Map(branch.map(([sha, message, files]) => [sha, { message, files }])),
  };
}

// runPaths drives the plugin as release-please's manifest does: preconfigure
// with every path's commits, then processCommits with each path's own parse.
async function runPaths(history, commitsByPath, repositoryConfig) {
  const config = repositoryConfig ?? Object.fromEntries(Object.keys(commitsByPath).map(path => [path, {}]));
  const built = new FirstParentPlugin(github, 'main', config, history, quiet);
  await built.preconfigure({}, commitsByPath, {});
  const kept = {};
  for (const [path, raw] of Object.entries(commitsByPath)) kept[path] = built.processCommits(parseConventionalCommits(raw, quiet));
  return kept;
}

// raw gives release-please's unparsed commits: the merge listed with the
// files its change touches, and the branch commits listed in this path.
const raw = (subject, branch, listed) => [
  { sha: 'm1', message: subject, files: branch.flatMap(([, , files]) => files) },
  ...branch.filter(([sha]) => listed.includes(sha)).map(([sha, message, files]) => ({ sha, message, files })),
];

const notes = commits => new DefaultChangelogNotes().buildNotes(commits, {
  host: 'https://github.com', owner: 'o', repository: 'r', version: '1.0.0', previousTag: 'v0.9.0', currentTag: 'v1.0.0', targetBranch: 'main', commits: [],
});

// A pull request batching a breaking core change with a sub-module that only
// gained a test: the sub-module's notes are empty, so it gets no release.
test('each release path counts what the merge changed there', async () => {
  const subject = 'feat(httpx)!: batch (#355)';
  const branch = [
    ['b1', 'feat(httpx)!: negotiate codecs', ['httpx/codec.go']],
    ['b2', 'test(httpx/oauth2): check the README', ['httpx/oauth2/readme_test.go']],
  ];
  const kept = await runPaths(landedBatch(subject, branch), {
    httpx: raw(subject, branch, ['b1']),
    'httpx/oauth2': raw(subject, branch, ['b2']),
  });

  const [core] = kept.httpx;
  assert.deepEqual([core.type, core.breaking], ['feat', true]);
  assert.match(await notes(kept.httpx), /BREAKING CHANGES/);

  const [oauth2] = kept['httpx/oauth2'];
  assert.deepEqual([oauth2.type, oauth2.breaking], ['test', false]);
  const written = await notes(kept['httpx/oauth2']);
  assert.doesNotMatch(written, /BREAKING|###/, 'no section, so release-please cuts no release');
});

// #372 merged after httpx 0.5.0, but its breaking commit was older than that
// release, where release-please cuts httpx's commits, so the commit's
// BREAKING CHANGE footer did not reach the notes.
test("a branch commit older than the path's last release is read from the history", async () => {
  const subject = 'fix(httpx)!: preserve independent options across repeated layer configuration (#372)';
  const footer = 'Repeated layer options apply in call order.';
  const branch = [
    ['b0', `fix(httpx)!: preserve independent options across repeated layer configuration\n\nBREAKING CHANGE: ${footer}`, ['httpx/client.go']],
    ['b1', 'test(httpx): close what the tests open', ['httpx/client_test.go']],
    ['b2', 'feat(httpx/oauth2): refresh early', ['httpx/oauth2/token.go']],
  ];
  const config = { httpx: {}, 'httpx/oauth2': {} };

  const kept = await runPaths(landedBatch(subject, branch), { httpx: raw(subject, branch, ['b1']) }, config);

  const [header] = kept.httpx;
  assert.deepEqual([header.type, header.breaking], ['fix', true], "another path's feature does not raise the type");
  assert.deepEqual(header.notes, [{ title: 'BREAKING CHANGE', text: footer }]);
  assert.match(await notes(kept.httpx), /Repeated layer options apply in call order\./);
});

// A branch commit release-please cannot parse gives no entry, so the branch
// commits the plugin sees are not the whole change there and the subject stays
// a floor.
test('a branch commit release-please cannot parse keeps the merge subject a floor in its path', async () => {
  const subject = 'feat(quarry)!: stream rows (#9)';
  const cases = [
    { name: 'unparseable', missing: ['b0', 'wip', ['quarry/stream.go']], floor: true },
    { name: 'a fixup', missing: ['b0', 'fixup! test(quarry): cover streaming', ['quarry/stream.go']], floor: true },
    { name: 'unparseable, in another path', missing: ['b0', 'wip', ['httpx/x.go']], floor: false },
  ];
  for (const tc of cases) {
    const branch = [tc.missing, ['b1', 'test(quarry): cover streaming', ['quarry/stream_test.go']], ['b2', 'feat(httpx)!: x', ['httpx/x.go']]];
    const kept = await runPaths(landedBatch(subject, branch), { quarry: raw(subject, branch, ['b1']) });

    const [header] = kept.quarry;
    assert.deepEqual([header.type, header.breaking], tc.floor ? ['feat', true] : ['test', false], tc.name);
  }
});

// release-please drops a branch commit it cannot parse, so its merge's entry
// loses the commit's BREAKING CHANGE while the job passes (#289). It indents
// #289's line and reads it, but not the line with an ideographic space in its
// first word.
test('a branch commit release-please cannot parse is named with its merge, unless reverted on the branch or read once indented', async () => {
  const subject = 'feat(quarry)!: refuse repeated cursor members (#287)';
  const read = "fix(quarry)!: read a BLOB as no decimal\n\nso\nparse_decimal(CAST('10.50' AS BLOB)) was '10.5'.\n\nBREAKING CHANGE: a BLOB is NULL.";
  const blob = read.replace('so\nparse_decimal', 'so\u3000parse_decimal');
  const branch = [['b1', 'feat(quarry)!: refuse repeated members', ['quarry/cursor.go']], ['b2', blob, ['quarry/sqlite.go']]];
  const run = async history => {
    const warnings = [];
    const built = new FirstParentPlugin(github, 'main', { quarry: {} }, history, { ...quiet, warn: m => warnings.push(m) });
    const commits = raw(subject, branch, ['b1', 'b2']);
    await built.preconfigure({}, { quarry: commits }, {});
    built.processCommits(parseConventionalCommits(commits, quiet));
    return warnings;
  };

  assert.deepEqual(await run(landedBatch(subject, branch)), [
    `m1 (${subject}) is missing what release-please cannot read of its branch commit b2 (fix(quarry)!: read a BLOB as no decimal): ` +
      "release-please cannot parse it (unexpected token '(' at 3:22, valid tokens [)]), so the release notes get none of its type, BREAKING CHANGE notes or issue references",
  ]);
  const reverted = { ...landedBatch(subject, branch), revertedWithin: new Set(['b2']) };
  assert.deepEqual(await run(reverted), []);
  const readable = [branch[0], ['b2', read, ['quarry/sqlite.go']]];
  assert.deepEqual(await run(landedBatch(subject, readable)), [], 'release-please reads the line it indents');
});

test("a branch commit touching only a path's exclude-paths leaves it complete", async () => {
  const subject = 'feat(quarry)!: stream rows (#9)';
  const branch = [
    ['b0', 'wip', ['quarry/testdata/rows.json']],
    ['b1', 'test(quarry): cover streaming', ['quarry/stream_test.go']],
    ['b2', 'feat(httpx)!: x', ['httpx/x.go']],
  ];
  const config = { quarry: { excludePaths: ['quarry/testdata'] }, httpx: {} };

  const kept = await runPaths(landedBatch(subject, branch), { quarry: raw(subject, branch, ['b1']) }, config);

  assert.deepEqual([kept.quarry[0].type, kept.quarry[0].breaking], ['test', false]);
});

// release-please cuts each path's commits at its last release, so two paths
// whose branch commits all predate it list the same merge alone. Each counts
// the branch commits that touch it: a breaking one touching only quarry/sdk
// gives quarry/sdk its note, and quarry, where the branch only added a test,
// a test entry. A commit release-please cannot parse leaves no trace in a
// parse, so paths whose parses then match still share one, and the merge is
// incomplete in both: each keeps its subject as a floor.
test('paths listing the same merge each count the branch commits that touch them', async () => {
  const subject = 'feat(quarry)!: stream rows (#9)';
  const cases = [
    {
      name: 'older than the release',
      other: ['b0', 'fix(quarry/sdk): close streams\n\nBREAKING CHANGE: Close returns an error.', ['quarry/sdk/c.go']],
      want: { quarry: ['test', false, []], 'quarry/sdk': ['fix', true, ['Close returns an error.']] },
    },
    {
      name: 'unparseable',
      other: ['b0', 'wip', ['quarry/sdk/c.go']],
      want: { quarry: ['feat', true, ['stream rows (#9)']], 'quarry/sdk': ['feat', true, ['stream rows (#9)']] },
    },
  ];
  for (const tc of cases) {
    const branch = [['b1', 'test(quarry): cover streaming', ['quarry/a_test.go', 'quarry/sdk/b_test.go']], tc.other, ['b2', 'feat!: x', ['x/y.go']]];
    const listed = raw(subject, branch, []);

    const kept = await runPaths(landedBatch(subject, branch), { quarry: listed, 'quarry/sdk': listed });

    for (const [path, want] of Object.entries(tc.want)) {
      const [header] = kept[path];
      assert.deepEqual([header.type, header.breaking, header.notes.map(n => n.text)], want, `${tc.name}: ${path}`);
    }
  }
});

test('without preconfigure, each merge counts at least as its subject, with a warning', () => {
  const warnings = [];
  const subject = 'feat(httpx)!: batch (#355)';
  const branch = [['b1', 'test(httpx/oauth2): check the README', ['httpx/oauth2/readme_test.go']], ['b2', 'feat(httpx)!: x', ['httpx/x.go']]];
  const built = new FirstParentPlugin(github, 'main', { 'httpx/oauth2': {} }, landedBatch(subject, branch), { ...quiet, warn: m => warnings.push(m) });

  const [header] = built.processCommits(parseConventionalCommits(raw(subject, branch, ['b1']), quiet));

  assert.deepEqual([header.type, header.breaking], ['feat', true]);
  assert.match(warnings.join('\n'), /no release path has these commits/);
});

// A pull request batching a breaking httpx change with a fix to quarry, which
// releases with quarry/quarrysql at one version; quarry/quarrysql gained only a
// test, which cuts no release of its own. Returns the version each path's
// release pull request gets, and what the plugins warned.
async function linkedRelease(linkedPlugin) {
  const warned = [];
  const logger = { ...quiet, warn: message => warned.push(message) };
  const subject = 'feat(httpx)!: batch (#400)';
  const branch = [
    ['b1', 'feat(httpx)!: negotiate codecs', ['httpx/codec.go']],
    ['b2', 'fix(quarry): close the rows', ['quarry/list.go']],
    ['b3', 'test(quarry/quarrysql): check the README', ['quarry/quarrysql/readme_test.go']],
  ];
  const history = landedBatch(subject, branch);
  const release = { releaseType: 'go', bumpMinorPreMajor: true, includeComponentInTag: true, tagSeparator: '/' };
  const config = {
    httpx: { ...release, component: 'httpx' },
    quarry: { ...release, component: 'quarry', excludePaths: ['quarry/quarrysql'] },
    'quarry/quarrysql': { ...release, component: 'quarry/quarrysql' },
  };
  const commitsByPath = {
    httpx: raw(subject, branch, ['b1']),
    quarry: raw(subject, branch, ['b2']),
    'quarry/quarrysql': raw(subject, branch, ['b3']),
  };
  const releasesByPath = Object.fromEntries(Object.keys(config).map(path => [path, {
    tag: new TagName(Version.parse('0.18.0'), config[path].component, '/', true), sha: 'r0', notes: '',
  }]));
  const strategiesByPath = {};
  for (const path of Object.keys(config)) {
    strategiesByPath[path] = await buildStrategy({ ...config[path], github, path, targetBranch: 'main' });
  }
  const firstParent = new FirstParentPlugin(github, 'main', config, history, logger);
  const linked = new LinkedVersions(github, 'main', config, 'quarry', ['quarry', 'quarry/quarrysql'], { merge: false, logger: quiet });
  const strategies = await firstParent.preconfigure(strategiesByPath, commitsByPath, releasesByPath);
  const configured = await linkedPlugin(linked, firstParent).preconfigure(strategies, commitsByPath, releasesByPath);
  const versions = {};
  for (const [path, strategy] of Object.entries(configured)) {
    const commits = firstParent.processCommits(parseConventionalCommits(commitsByPath[path], quiet));
    const pr = await strategy.buildReleasePullRequest(commits, releasesByPath[path]);
    versions[path] = pr?.version?.toString();
  }
  return { versions, warned };
}

// first-parent releases httpx as the breaking change and quarry as the fix
// its branch holds there, and the linked group follows quarry:
// quarry/quarrysql's test cuts no release, so linked-versions appends the
// commit that releases it at the group's version, which first-parent still
// finds the path's commits beside. linked-versions alone reads the merge's
// "!" among the raw commits: it releases quarry as a breaking change, and
// counts quarry/quarrysql as releasing, so it adds no commit there, and
// first-parent's notes for it are empty: the group splits.
test('a linked group takes the version first-parent gives its members', async () => {
  const followed = await linkedRelease((linked, firstParent) => new FirstParentLinkedVersions(linked, firstParent));
  assert.deepEqual(followed.versions, { httpx: '0.19.0', quarry: '0.18.1', 'quarry/quarrysql': '0.18.1' });
  assert.deepEqual(followed.warned.filter(w => w.includes('no release path')), []);
  const unprocessed = await linkedRelease(linked => linked);
  assert.deepEqual(unprocessed.versions, { httpx: '0.19.0', quarry: '0.19.0', 'quarry/quarrysql': undefined }, 'linked-versions alone reads the raw commits');
});

test('the runner links versions through first-parent', () => {
  const firstParent = new FirstParentPlugin(github, 'main', { quarry: {} }, { mergeOf: new Map(), messageOf: new Map() }, quiet);
  const linked = new LinkedVersions(github, 'main', { quarry: {} }, 'g', ['quarry'], { merge: false, logger: quiet });
  const wrapped = new FirstParentLinkedVersions(linked, firstParent);
  assert.ok(wrapped instanceof LinkedVersions);
  assert.deepEqual([wrapped.groupName, [...wrapped.components], wrapped.merge], ['g', ['quarry'], false]);
});

test('the runner runs first-parent first and go-work-sum last, adding either the config does not name', () => {
  const firstParent = new FirstParentPlugin(github, 'main', { quarry: {} }, { mergeOf: new Map(), messageOf: new Map() }, quiet);
  const goWorkSum = new GoWorkSumPlugin(github, 'main', { quarry: {} }, quiet);
  const linked = new LinkedVersions(github, 'main', { quarry: {} }, 'g', ['quarry'], { merge: false, logger: quiet });
  const other = { run: async candidates => candidates };
  const build = { [FIRST_PARENT]: () => firstParent, [GO_WORK_SUM]: () => goWorkSum };

  const warned = [];
  const named = runnerPlugins([goWorkSum, linked, firstParent, other], build, type => warned.push(type));
  assert.equal(named.length, 4);
  assert.equal(named[0], firstParent);
  assert.ok(named[1] instanceof FirstParentLinkedVersions && named[1].firstParent === firstParent);
  assert.equal(named[2], other);
  assert.equal(named[3], goWorkSum);
  assert.deepEqual(warned, []);

  const added = runnerPlugins([other], build, type => warned.push(type));
  assert.deepEqual(added, [firstParent, other, goWorkSum]);
  assert.deepEqual(warned, [FIRST_PARENT, GO_WORK_SUM]);
});
