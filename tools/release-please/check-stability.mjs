// The pull-request stability check (quarry/docs/stability.md): fails when a
// released Go module's API breaks and release-please will not release that
// module from the pull request as breaking, or when quarry's ledgers take
// back what its latest release recorded.
//
//   node tools/release-please/check-stability.mjs --base origin/main [--head HEAD] --title TITLE [--number N] [--body-file description.md]
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { parseArgs } from 'node:util';
import { setLogger } from 'release-please';
import { annotation } from './outputs.mjs';
import { apicompatTool, checkStability, Worktrees } from './stability.mjs';

const RULES = 'CONTRIBUTING.md#api-compatibility';
const quiet = { error() {}, warn() {}, info() {}, debug() {}, trace() {} };

function parseOptions() {
  const { values } = parseArgs({
    options: {
      base: { type: 'string' },
      head: { type: 'string', default: 'HEAD' },
      // The pull request's title and number: its merge commit's message.
      title: { type: 'string' },
      number: { type: 'string' },
      // The pull request's description, for its BEGIN_COMMIT_OVERRIDE block.
      'body-file': { type: 'string' },
      checkout: { type: 'string', default: '.' },
      'config-file': { type: 'string', default: 'release-please-config.json' },
      'manifest-file': { type: 'string', default: '.release-please-manifest.json' },
    },
  });
  if (!values.base) throw new Error('--base is required');
  if (!values.title) throw new Error('--title is required: the pull request\'s title is its merge commit\'s subject, which release-please reads');
  if (values.number !== undefined && !/^[1-9][0-9]*$/.test(values.number)) throw new Error(`--number ${values.number} is not a pull request number`);
  return values;
}

async function main() {
  const args = parseOptions();
  const body = args['body-file'] === undefined ? '' : fs.readFileSync(args['body-file'], 'utf8');
  const pullRequest = {
    base: args.base,
    head: args.head,
    title: args.title,
    number: args.number === undefined ? undefined : Number(args.number),
    body,
  };
  setLogger(quiet);
  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'check-stability-'));
  const worktrees = new Worktrees(args.checkout, scratch);
  const cleanUp = () => {
    worktrees.close();
    fs.rmSync(scratch, { recursive: true, force: true });
  };
  const stop = signal => {
    cleanUp();
    process.exit(signal === 'SIGINT' ? 130 : 143);
  };
  process.once('SIGINT', stop);
  process.once('SIGTERM', stop);
  try {
    const result = await checkStability(args.checkout, pullRequest, {
      configFile: args['config-file'],
      manifestFile: args['manifest-file'],
      compare: apicompatTool(scratch),
      worktrees,
    });
    report(result, args);
  } finally {
    cleanUp();
  }
}

function report({ api, ledgers, notes }, args) {
  for (const note of notes) console.log(note);
  for (const { path: releasePath, tag, breaks } of api) {
    const text = `${releasePath} breaks its API against ${tag}, and no commit of the pull request that touches it is breaking as release-please reads it: mark the commit that makes the change with "!" or a BREAKING CHANGE footer naming the replacement, or set the commit override (${RULES})`;
    console.log(annotation('error', 'API compatibility', text));
    for (const change of breaks) console.log(`  ${change}`);
  }
  for (const problem of ledgers) {
    console.log(annotation('error', 'Stability ledgers', `${problem} (quarry/docs/stability.md)`));
  }
  const failed = api.length + ledgers.length > 0;
  console.log(`${args.base}...${args.head} read as release-please will release it; ${failed ? 'fix the errors above' : 'no released API or ledger is taken back'}`);
  if (failed) process.exitCode = 1;
}

try {
  await main();
} catch (err) {
  console.error(`check-stability failed: ${err.stack ?? err}`);
  process.exitCode = 2;
}
