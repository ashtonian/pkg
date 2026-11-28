// Go's module files as the go command reads and writes them: the directives
// of go.mod and go.work, version order, and go.sum (and go.work.sum) lines.
import { createHash } from 'node:crypto';

// directives returns a go.mod or go.work file's directives, each as its verb
// and fields, a block's lines each under the block's verb. Comments go; a
// quoted field is unquoted.
function directives(text) {
  const read = [];
  let block = null;
  for (const line of text.split('\n')) {
    const fields = [];
    for (const [token] of line.matchAll(TOKEN)) {
      if (token.startsWith('//')) break;
      fields.push(unquote(token));
    }
    if (fields.length === 0) continue;
    if (block !== null) {
      if (fields[0] === ')') block = null;
      else read.push([block, ...fields]);
    } else if (fields.length === 2 && fields[1] === '(') {
      block = fields[0];
    } else {
      read.push(fields);
    }
  }
  return read;
}

// A token: an interpreted or raw string, a parenthesis, a comment to the end
// of the line, or a run of anything else.
const TOKEN = /"(?:[^"\\]|\\.)*"|`[^`]*`|[()]|\/\/.*$|(?:[^\s()"`/]|\/(?!\/))+/g;

const unquote = token => {
  if (token.startsWith('"')) return JSON.parse(token);
  if (token.startsWith('`')) return token.slice(1, -1);
  return token;
};

// parseGoMod returns a go.mod file's module path, the version it requires of
// each module, and the modules it replaces with a directory, by that
// directory.
export function parseGoMod(text) {
  let module = '';
  const requires = new Map();
  const replaces = new Map();
  for (const [verb, ...fields] of directives(text)) {
    if (verb === 'module') module = fields[0] ?? '';
    if (verb === 'require' && fields.length >= 2) requires.set(fields[0], fields[1]);
    if (verb === 'replace') {
      const arrow = fields.indexOf('=>');
      const target = fields[arrow + 1] ?? '';
      if (arrow > 0 && /^\.{1,2}(\/|$)/.test(target)) replaces.set(fields[0], target);
    }
  }
  return { module, requires, replaces };
}

// parseGoWork returns the directories a go.work file's use directives name,
// as written.
export function parseGoWork(text) {
  return directives(text).filter(([verb, dir]) => verb === 'use' && dir !== undefined).map(([, dir]) => dir);
}

// compareSemver orders two versions as golang.org/x/mod/semver's Compare
// does: an invalid version sorts below every valid one and equal to another
// invalid one, build metadata counts for nothing, and a pre-release sorts
// below its release, identifier by identifier.
export function compareSemver(v, w) {
  const pv = parseSemver(v);
  const pw = parseSemver(w);
  if (pv === null && pw === null) return 0;
  if (pv === null) return -1;
  if (pw === null) return 1;
  return compareNumber(pv.major, pw.major) || compareNumber(pv.minor, pw.minor) || compareNumber(pv.patch, pw.patch) ||
    comparePrerelease(pv.prerelease, pw.prerelease);
}

// The shorthands vMAJOR and vMAJOR.MINOR are valid, as semver.Compare takes
// them; numbers carry no leading zero.
const NUMBER = '0|[1-9][0-9]*';
const IDENTIFIER = '[0-9A-Za-z-]+';
const SEMVER = new RegExp(
  `^v(${NUMBER})(?:\\.(${NUMBER})(?:\\.(${NUMBER})(-${IDENTIFIER}(?:\\.${IDENTIFIER})*)?(\\+${IDENTIFIER}(?:\\.${IDENTIFIER})*)?)?)?$`);

function parseSemver(v) {
  const match = SEMVER.exec(v);
  if (match === null) return null;
  const [, major, minor = '0', patch = '0', prerelease = ''] = match;
  // A numeric pre-release identifier carries no leading zero either.
  if (prerelease.slice(1).split('.').some(id => /^0[0-9]+$/.test(id))) return null;
  return { major, minor, patch, prerelease };
}

// Numbers compare as decimal strings of any length.
const compareNumber = (x, y) => (x.length - y.length) || (x < y ? -1 : x > y ? 1 : 0);

function comparePrerelease(x, y) {
  if (x === y) return 0;
  if (x === '') return 1;
  if (y === '') return -1;
  const xs = x.slice(1).split('.');
  const ys = y.slice(1).split('.');
  for (let i = 0; i < Math.min(xs.length, ys.length); i++) {
    const [dx, dy] = [xs[i], ys[i]];
    if (dx === dy) continue;
    const [nx, ny] = [/^[0-9]+$/.test(dx), /^[0-9]+$/.test(dy)];
    if (nx !== ny) return nx ? -1 : 1;
    if (nx) return compareNumber(dx, dy);
    return dx < dy ? -1 : 1;
  }
  return xs.length < ys.length ? -1 : 1;
}

// compareModuleVersions orders {path, version} as golang.org/x/mod/module's
// Sort does: by path, then by version, where a go.sum version's "/go.mod"
// suffix sorts after the bare version.
export function compareModuleVersions(a, b) {
  if (a.path !== b.path) return a.path < b.path ? -1 : 1;
  const [vi, fi = ''] = splitFile(a.version);
  const [vj, fj = ''] = splitFile(b.version);
  if (vi !== vj) return compareSemver(vi, vj);
  return fi < fj ? -1 : fi > fj ? 1 : 0;
}

const splitFile = version => {
  const slash = version.indexOf('/');
  return slash < 0 ? [version] : [version.slice(0, slash), version.slice(slash)];
};

// goModSum is the go command's checksum of a go.mod file, the one go.sum
// records on its "<module> <version>/go.mod" line: golang.org/x/mod's
// dirhash.Hash1 over a tree holding that one file.
export function goModSum(content) {
  const file = createHash('sha256').update(content, 'utf8').digest('hex');
  return `h1:${createHash('sha256').update(`${file}  go.mod\n`, 'utf8').digest('base64')}`;
}

// The checksum of an empty go.mod, which an old go command wrote for
// non-modules; the go command drops it on reading.
const EMPTY_GO_MOD_SUM = 'h1:G7mAYYxgmS0lVkHyy2hEOLQCFB0DlQFTMLWggykrydY=';

// readGoSum parses a go.sum or go.work.sum file into a map from each module
// version ("<path> <version>") to its {path, version, sums}, as the go
// command reads it. A line without three fields is refused, as go refuses it.
export function readGoSum(text, file = 'go.sum') {
  const entries = new Map();
  text.split('\n').forEach((line, i) => {
    const fields = line.trim().split(/\s+/).filter(Boolean);
    if (fields.length === 0) return;
    if (fields.length !== 3) throw new Error(`malformed ${file}: line ${i + 1} has ${fields.length} fields, not 3: ${JSON.stringify(line)}`);
    const [path, version, sum] = fields;
    if (sum === EMPTY_GO_MOD_SUM) return;
    const key = `${path} ${version}`;
    if (!entries.has(key)) entries.set(key, { path, version, sums: [] });
    entries.get(key).sums.push(sum);
  });
  return entries;
}

// writeGoSum writes entries as the go command writes a go.sum file
// (cmd/go/internal/modfetch's tidyGoSum): module versions in module.Sort's
// order, each one's checksums in string order without repeats, a line each.
export function writeGoSum(entries) {
  let text = '';
  for (const { path, version, sums } of [...entries.values()].sort(compareModuleVersions)) {
    for (const sum of [...new Set(sums)].sort()) text += `${path} ${version} ${sum}\n`;
  }
  return text;
}
