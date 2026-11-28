import assert from 'node:assert/strict';
import test from 'node:test';
import { compareSemver, goModSum, parseGoMod, parseGoWork, readGoSum, writeGoSum } from './gomod.mjs';

test('go.mod directives in lines and blocks, with comments and quotes', () => {
  const mod = parseGoMod([
    'module "example.com/m" // the module',
    'go 1.27.0',
    'require example.com/one v1.0.0',
    'require (',
    '\texample.com/two v0.2.0 // x-release-please-version',
    '\t// example.com/gone v9.9.9',
    '\texample.com/three v0.0.0-20240101000000-abcdefabcdef // indirect',
    ')',
    'require(',
    '\texample.com/four v4.0.0+incompatible',
    ')',
    'replace example.com/two => ../two',
    'replace (',
    '\texample.com/three v0.0.0-20240101000000-abcdefabcdef => ./three',
    '\texample.com/one => example.com/fork v1.0.1',
    ')',
  ].join('\n'));
  assert.equal(mod.module, 'example.com/m');
  assert.deepEqual([...mod.requires], [
    ['example.com/one', 'v1.0.0'],
    ['example.com/two', 'v0.2.0'],
    ['example.com/three', 'v0.0.0-20240101000000-abcdefabcdef'],
    ['example.com/four', 'v4.0.0+incompatible'],
  ]);
  assert.deepEqual(mod.replaces, [
    { path: 'example.com/two', version: undefined, dir: '../two' },
    { path: 'example.com/three', version: 'v0.0.0-20240101000000-abcdefabcdef', dir: './three' },
    { path: 'example.com/one', version: undefined, target: { path: 'example.com/fork', version: 'v1.0.1' } },
  ]);
});

test("go.work's use and replace directives", () => {
  const work = parseGoWork([
    'go 1.27.0',
    '',
    'use ./single',
    'use (',
    '\t./a // first',
    '\t"./b c"',
    '\t`./raw (dir)`',
    '\t.',
    ')',
    '// use ./commented',
    'replace example.com/x v1.0.0 => /abs/x',
    'replace "example.com/y" => example.com/z v0.3.0',
  ].join('\n'));
  assert.deepEqual(work.uses, ['./single', './a', './b c', './raw (dir)', '.']);
  assert.deepEqual(work.replaces, [
    { path: 'example.com/x', version: 'v1.0.0', dir: '/abs/x' },
    { path: 'example.com/y', version: undefined, target: { path: 'example.com/z', version: 'v0.3.0' } },
  ]);
});

// The go command reads a carriage return as space, and a comment as running
// to the end of the line, past one.
test('go.mod and go.work with CRLF line endings', () => {
  const mod = parseGoMod('module example.com/m // the module\r\n\r\ngo 1.27.0\r\nrequire (\r\n\texample.com/a v1.0.0 // a\rcomment\r\n)\r\nreplace example.com/a => ../a\r\n');
  assert.equal(mod.module, 'example.com/m');
  assert.deepEqual([...mod.requires], [['example.com/a', 'v1.0.0']]);
  assert.deepEqual(mod.replaces, [{ path: 'example.com/a', version: undefined, dir: '../a' }]);
  assert.deepEqual(parseGoWork('go 1.27.0\r\nuse (\r\n\t./a // first\r\n\t"./b c"\r\n)\r\n').uses, ['./a', './b c']);
});

test("a go.mod or go.work the go command refuses throws, naming file and line", () => {
  const refused = [
    ['module example.com/m\nrequire "example.com/a v1.0.0\n', /: go\.mod:2: unterminated string$/],
    ['module example.com/m\nrequire (\n\texample.com/a v1.0.0\n', /: go\.mod:2: the require block has no closing parenthesis$/],
    ['module example.com/m\nrequire (\n\texample.com/a (v1.0.0)\n)\n', /: go\.mod:3: unexpected parenthesis in the require block$/],
    ['module example.com/m\nrequire example.com/a ( v1.0.0\n', /: go\.mod:2: unexpected parenthesis$/],
    ['go 1.27.0\nrequire example.com/a v1.0.0\n', /: go\.mod: no module statement$/],
    ['module example.com/m\nmodule example.com/n\n', /: go\.mod:2: repeated module statement$/],
    ['module example.com/m\nrequire example.com/a\n', /: go\.mod:2: usage: require module\/path v1\.2\.3$/],
    ['module example.com/m\nrequire example.com/a v1\n', /: go\.mod:2: usage: require/],
    ['module example.com/m\nrequire example.com/a "v1.0.0\\q"\n', /: go\.mod:2: invalid quoted string/],
    ['module example.com/m\nreplace example.com/a ../a\n', /: go\.mod:2: usage: replace/],
    ['module example.com/m\nreplace example.com/a => a\n', /: go\.mod:2: usage: replace/],
    ['module example.com/m\nreplace example.com/a => example.com/b\n', /: go\.mod:2: usage: replace/],
    ['module example.com/m\nreplace example.com/a v1 => ../a\n', /: go\.mod:2: usage: replace/],
  ];
  for (const [text, error] of refused) assert.throws(() => parseGoMod(text), error, JSON.stringify(text));
  assert.throws(() => parseGoMod('module a b\n', 'x/go.mod'), /: x\/go\.mod:1: usage: module module\/path$/);
  assert.throws(() => parseGoWork('use ./a ./b\n'), /: go\.work:1: usage: use local\/dir$/);
  assert.throws(() => parseGoWork('use (\n\t./a\n'), /: go\.work:1: the use block has no closing parenthesis$/);
});

// Directives nothing here reads (go, toolchain, tool, exclude, retract and
// those a later go adds) hold nothing the lines depend on.
test('directives nothing here reads are skipped', () => {
  const mod = parseGoMod('module example.com/m\ngo 1.27.0\ntoolchain go1.27.4\ntool example.com/t\nexclude example.com/a v0.9.0\nretract [v0.1.0, v0.2.0]\nfuture directive\n');
  assert.deepEqual([mod.module, [...mod.requires], mod.replaces], ['example.com/m', [], []]);
});

// x/mod/semver.Compare's order (golang.org/x/mod v0.43.0).
test('versions compare as semver.Compare compares them', () => {
  const ascending = ['v0.0.0-20240101000000-abcdefabcdef', 'v0.9.0', 'v1.0.0-alpha', 'v1.0.0-alpha.1', 'v1.0.0-alpha.beta',
    'v1.0.0-beta', 'v1.0.0-beta.2', 'v1.0.0-beta.11', 'v1.0.0-rc.1', 'v1.0.0', 'v1.2.0', 'v1.10.0', 'v10.0.0'];
  for (let i = 0; i < ascending.length; i++) {
    for (let j = 0; j < ascending.length; j++) {
      assert.equal(Math.sign(compareSemver(ascending[i], ascending[j])), Math.sign(i - j), `${ascending[i]} against ${ascending[j]}`);
    }
  }
  assert.equal(compareSemver('v1', 'v1.0.0'), 0, 'a shorthand');
  assert.equal(compareSemver('v1.2', 'v1.2.0'), 0, 'a shorthand');
  assert.equal(compareSemver('v2.0.0+incompatible', 'v2.0.0'), 0, 'build metadata');
  for (const invalid of ['1.0.0', 'v01.0.0', 'v1.0.0-01', 'v1.0-pre', 'v1.0.0-', 'v1.0.0-a..b', 'vx']) {
    assert.equal(compareSemver(invalid, 'v0.0.0'), -1, `${invalid} sorts below every valid version`);
    assert.equal(compareSemver(invalid, 'bad'), 0, `${invalid} equals another invalid version`);
  }
});

// The expected order is what the go command writes: golang.org/x/mod
// v0.43.0's module.Sort over the module versions, each one's checksums sorted
// and deduplicated (cmd/go/internal/modfetch's tidyGoSum), run on these lines.
test('go.sum lines are written in the order the go command writes them', () => {
  const read = readGoSum([
    'example.com/b v1.0.0/go.mod h1:B1=',
    'example.com/a v1.10.0/go.mod h1:A10=',
    'example.com/a v1.9.0/go.mod h1:A9=',
    'example.com/a v1.9.0 h1:A9zip=',
    'example.com/a v1.2.0/go.mod h1:A2=',
    'example.com/a v1.2.0-rc.10/go.mod h1:A2rc10=',
    '',
    'example.com/a v1.2.0-rc.2/go.mod h1:A2rc2=',
    'example.com/a v1.2.0-rc.2.x/go.mod h1:A2rc2x=',
    'example.com/a v1.2.0-alpha/go.mod h1:A2alpha=',
    'example.com/a v0.0.0-20240101000000-abcdefabcdef/go.mod h1:Apseudo=',
    'example.com/a v1.2.1-0.20240101000000-abcdefabcdef/go.mod h1:Apseudo2=',
    'example.com/a/sub v0.1.0/go.mod h1:S=',
    'example.com/a-b v0.1.0/go.mod h1:AB=',
    'example.com/c v2.0.0+incompatible/go.mod h1:C2=',
    'example.com/c v2.0.0+incompatible h1:C2zip=',
    'example.com/c v1.0.0/go.mod h1:C1=',
    'example.com/d v1.0.0/go.mod h1:Dz=',
    'example.com/d v1.0.0/go.mod h1:Da=',
    '  example.com/d   v1.0.0/go.mod h1:Da=\r',
    'example.com/e v1.0.0/go.mod h1:G7mAYYxgmS0lVkHyy2hEOLQCFB0DlQFTMLWggykrydY=',
  ].join('\n'));
  assert.equal(writeGoSum(read), [
    'example.com/a v0.0.0-20240101000000-abcdefabcdef/go.mod h1:Apseudo=',
    'example.com/a v1.2.0-alpha/go.mod h1:A2alpha=',
    'example.com/a v1.2.0-rc.2/go.mod h1:A2rc2=',
    'example.com/a v1.2.0-rc.2.x/go.mod h1:A2rc2x=',
    'example.com/a v1.2.0-rc.10/go.mod h1:A2rc10=',
    'example.com/a v1.2.0/go.mod h1:A2=',
    'example.com/a v1.2.1-0.20240101000000-abcdefabcdef/go.mod h1:Apseudo2=',
    'example.com/a v1.9.0 h1:A9zip=',
    'example.com/a v1.9.0/go.mod h1:A9=',
    'example.com/a v1.10.0/go.mod h1:A10=',
    'example.com/a-b v0.1.0/go.mod h1:AB=',
    'example.com/a/sub v0.1.0/go.mod h1:S=',
    'example.com/b v1.0.0/go.mod h1:B1=',
    'example.com/c v1.0.0/go.mod h1:C1=',
    'example.com/c v2.0.0+incompatible h1:C2zip=',
    'example.com/c v2.0.0+incompatible/go.mod h1:C2=',
    'example.com/d v1.0.0/go.mod h1:Da=',
    'example.com/d v1.0.0/go.mod h1:Dz=',
    '',
  ].join('\n'));
  assert.equal(writeGoSum(readGoSum('')), '');
});

test('a go.sum line without three fields is refused', () => {
  assert.throws(() => readGoSum('example.com/a v1.0.0/go.mod h1:A=\nexample.com/b v1.0.0\n', 'go.work.sum'),
    /malformed go\.work\.sum: line 2 has 2 fields, not 3/);
});

// cmd/go/internal/modfetch's emptyGoModHash: the go command's own checksum of
// an empty go.mod.
test("a go.mod's checksum is the go command's", () => {
  assert.equal(goModSum(''), 'h1:G7mAYYxgmS0lVkHyy2hEOLQCFB0DlQFTMLWggykrydY=');
});
