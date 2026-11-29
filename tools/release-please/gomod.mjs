// Go's module files as the go command reads and writes them: the directives
// of go.mod and go.work, version order, and go.sum (and go.work.sum) lines.
import { createHash } from 'node:crypto';

// directives returns a go.mod or go.work file's directives, each {verb,
// args, at}, a block's lines each under the block's verb, as
// golang.org/x/mod/modfile reads them: a comment runs from // to the end of
// the line, a carriage return is space, and a quoted argument is unquoted. at
// names the file and line. Text modfile cannot read throws.
function directives(text, file) {
  const read = [];
  let block = null;
  text.split('\n').forEach((line, i) => {
    const at = `${file}:${i + 1}`;
    const tokens = lineTokens(line, at);
    if (tokens.length === 0) return;
    const parenthesized = tokens.some(token => token === OPEN || token === CLOSE);
    if (block !== null) {
      if (tokens.length === 1 && tokens[0] === CLOSE) block = null;
      else if (parenthesized) throw new Error(`${at}: unexpected parenthesis in the ${block.verb} block`);
      else read.push({ verb: block.verb, args: tokens, at });
    } else if (tokens.length === 2 && typeof tokens[0] === 'string' && tokens[1] === OPEN) {
      block = { verb: tokens[0], at };
    } else if (parenthesized) {
      throw new Error(`${at}: unexpected parenthesis`);
    } else {
      read.push({ verb: tokens[0], args: tokens.slice(1), at });
    }
  });
  if (block !== null) throw new Error(`${block.at}: the ${block.verb} block has no closing parenthesis`);
  return read;
}

// A token: an interpreted or raw string, a parenthesis, a comment to the end
// of the line, or a run of anything else. Only an unterminated string is
// left over.
const TOKEN = /"(?:[^"\\]|\\.)*"|`[^`]*`|[()]|\/\/[\s\S]*|(?:[^\s()"`/]|\/(?!\/))+/g;
// Parentheses as tokens, which a quoted "(" is not.
const OPEN = Symbol('(');
const CLOSE = Symbol(')');

function lineTokens(line, at) {
  const tokens = [];
  let end = 0;
  for (const match of line.matchAll(TOKEN)) {
    if (line.slice(end, match.index).trim() !== '') break;
    end = match.index + match[0].length;
    const [token] = match;
    if (token.startsWith('//')) return tokens;
    tokens.push(token === '(' ? OPEN : token === ')' ? CLOSE : unquote(token, at));
  }
  if (line.slice(end).trim() !== '') throw new Error(`${at}: unterminated string`);
  return tokens;
}

function unquote(token, at) {
  if (token.startsWith('`')) return token.slice(1, -1);
  if (!token.startsWith('"')) return token;
  try {
    return JSON.parse(token);
  } catch {
    throw new Error(`${at}: invalid quoted string ${token}`);
  }
}

// parseGoMod returns a go.mod file's module path, the version it requires of
// each module, and its replacements (see replacement). A file the go command
// refuses to read, by the directives read here, throws naming file and
// line; directives nothing here reads are skipped.
export function parseGoMod(text, file = 'go.mod') {
  let module;
  const requires = new Map();
  const replaces = [];
  for (const { verb, args, at } of directives(text, file)) {
    if (verb === 'module') {
      if (module !== undefined) throw new Error(`${at}: repeated module statement`);
      if (args.length !== 1) throw new Error(`${at}: usage: module module/path`);
      module = args[0];
    } else if (verb === 'require') {
      if (args.length !== 2 || !canonicalVersion(args[1])) throw new Error(`${at}: usage: require module/path v1.2.3`);
      requires.set(args[0], args[1]);
    } else if (verb === 'replace') {
      replaces.push(replacement(args, at));
    }
  }
  if (module === undefined) throw new Error(`${file}: no module statement`);
  return { module, requires, replaces };
}

// parseGoWork returns a go.work file's use directories, as written, and its
// replacements.
export function parseGoWork(text, file = 'go.work') {
  const uses = [];
  const replaces = [];
  for (const { verb, args, at } of directives(text, file)) {
    if (verb === 'use') {
      if (args.length !== 1) throw new Error(`${at}: usage: use local/dir`);
      uses.push(args[0]);
    } else if (verb === 'replace') {
      replaces.push(replacement(args, at));
    }
  }
  return { uses, replaces };
}

// replacement reads a replace directive: {path, version, dir} for a module
// (at any version, or the one version) replaced with a directory, or {path,
// version, target: {path, version}} for one replaced with a module version.
function replacement(args, at) {
  const usage = `${at}: usage: replace module/path [v1.2.3] => other/module v1.4.5 or replace module/path [v1.2.3] => ../local/directory`;
  const arrow = args.indexOf('=>');
  if (arrow !== 1 && arrow !== 2) throw new Error(usage);
  const [path, version] = args.slice(0, arrow);
  if (version !== undefined && !canonicalVersion(version)) throw new Error(usage);
  const target = args.slice(arrow + 1);
  if (target.length === 1 && DIRECTORY.test(target[0])) return { path, version, dir: target[0] };
  if (target.length === 2 && canonicalVersion(target[1])) return { path, version, target: { path: target[0], version: target[1] } };
  throw new Error(usage);
}

// modfile.IsDirectoryPath: rooted, or ".", "..", or starting ./ or ../.
const DIRECTORY = /^(?:\.{1,2}(?:\/|$)|\/)/;

// A go.mod version is a full one, vMAJOR.MINOR.PATCH, not a shorthand.
const canonicalVersion = v => parseSemver(v) !== null && /^v[0-9]+\.[0-9]+\.[0-9]+(?:[-+]|$)/.test(v);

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
