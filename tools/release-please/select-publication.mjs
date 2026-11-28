// The release of a path a push's run publishes to npm, and those it refuses
// (publication.mjs), as the release-please workflow's sdk-release job's
// outputs: tag, the release tagged at the push's head or empty, and
// refusals, one line per refused release saying how to publish it.
//
//   node tools/release-please/select-publication.mjs --path parse --pushed <before>..<after>
import fs from 'node:fs';
import { parseArgs } from 'node:util';
import { Output } from './outputs.mjs';
import { publication, refusal } from './publication.mjs';
import { PushOutsideHistory, parsePushed } from './release-sums.mjs';

function parseOptions() {
  const { values } = parseArgs({
    options: {
      path: { type: 'string' },
      pushed: { type: 'string' },
      remote: { type: 'string', default: 'origin' },
      checkout: { type: 'string', default: '.' },
      repo: { type: 'string', default: process.env.GITHUB_REPOSITORY },
    },
  });
  if (!values.path || values.pushed === undefined) throw new Error('give --path <release path> and --pushed <before>..<after>');
  if (!values.repo) throw new Error('give --repo owner/name, or run under GitHub Actions');
  return { ...values, pushed: parsePushed(values.pushed) };
}

function main() {
  const args = parseOptions();
  let selected;
  try {
    selected = publication(args.checkout, { path: args.path, remote: args.remote, ...args.pushed });
  } catch (err) {
    if (err instanceof PushOutsideHistory) throw new Error(`${err.message}; publish each ${args.path} release the push brought from its tag (CONTRIBUTING.md, "Parse SDK publication")`);
    throw err;
  }
  const { head, tag, refused } = selected;
  console.log(tag === '' ? `${args.path}: no release is tagged at ${head}; nothing to publish` : `${args.path}: ${head} is tagged ${tag}; publish follows the push's ci`);
  const refusals = refused.map(release => refusal(release, { repository: args.repo, head, published: tag }));
  for (const { tag: other, commit } of refused) console.log(`${args.path}: ${other}, tagged at ${commit} before the push's head, has no run of its own; unpublished fails naming it`);

  const file = process.env.GITHUB_OUTPUT;
  if (!file) return;
  const output = new Output(text => fs.appendFileSync(file, text));
  output.set('tag', tag);
  output.set('refusals', refusals.join('\n'));
}

try {
  main();
} catch (err) {
  console.error(`select-publication failed: ${err.message ?? err}`);
  process.exitCode = 2;
}
