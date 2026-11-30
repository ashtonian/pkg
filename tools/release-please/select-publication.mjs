// The release of a path a push's run publishes to npm, and those it refuses
// (publication.mjs), as the release-please workflow's sdk-release job's
// outputs: tag, the release tagged at the push's head or empty, and
// refusals, one line per refused release saying how to publish it.
//
//   node tools/release-please/select-publication.mjs --path quarry --pushed <before>..<after> [--release-shas <json> --workflow <file>]
//
// With --release-shas, the commits the run's release-please job tagged, a
// release among them at a commit before the push is refused unless a run of
// --workflow on that commit publishes it, read from the Actions API at
// GITHUB_API_URL with GITHUB_TOKEN (runs.mjs).
import fs from 'node:fs';
import { parseArgs } from 'node:util';
import { Output } from './outputs.mjs';
import { earlierPublication, earlierRefusal, isPrerelease, publication, refusal, unpublishedEarlier } from './publication.mjs';
import { PushOutsideHistory, parsePushed, parseReleaseShas } from './release-sums.mjs';
import { actionsRuns } from './runs.mjs';

const WORKFLOW_FILE = /^[\w.-]+\.ya?ml$/;

function parseOptions() {
  const { values } = parseArgs({
    options: {
      path: { type: 'string' },
      pushed: { type: 'string' },
      'release-shas': { type: 'string' },
      workflow: { type: 'string' },
      remote: { type: 'string', default: 'origin' },
      checkout: { type: 'string', default: '.' },
      repo: { type: 'string', default: process.env.GITHUB_REPOSITORY },
    },
  });
  if (!values.path || values.pushed === undefined) throw new Error('give --path <release path> and --pushed <before>..<after>');
  if (!values.repo) throw new Error('give --repo owner/name, or run under GitHub Actions');
  if ((values['release-shas'] === undefined) !== (values.workflow === undefined)) {
    throw new Error('give --release-shas <json> with --workflow <file>, the workflow whose runs publish the releases it tagged');
  }
  if (values.workflow !== undefined && !WORKFLOW_FILE.test(values.workflow)) {
    throw new Error(`--workflow takes a workflow's file name, such as release-please.yml, not ${JSON.stringify(values.workflow)}`);
  }
  return { ...values, pushed: parsePushed(values.pushed), tagged: parseReleaseShas(values['release-shas']) };
}

async function main() {
  const args = parseOptions();
  let selected;
  try {
    selected = publication(args.checkout, { path: args.path, remote: args.remote, tagged: args.tagged, ...args.pushed });
  } catch (err) {
    if (err instanceof PushOutsideHistory) throw new Error(`${err.message}; publish each ${args.path} release the push brought from its tag (CONTRIBUTING.md, "Quarry SDK publication")`);
    throw err;
  }
  const { head, tag, refused, earlier, later } = selected;
  console.log(tag === '' ? `${args.path}: no release is tagged at ${head}; nothing to publish` : `${args.path}: ${head} is tagged ${tag}; publish follows the push's ci`);
  for (const { tag: other, commit } of refused) {
    const why = isPrerelease(args.path, other) ? ', is a pre-release, and publication is stable-only' : " before the push's head, has no run of its own";
    console.log(`${args.path}: ${other}, tagged at ${commit}${why}; unpublished fails naming it`);
  }
  for (const { tag: other, commit } of later) console.log(`${args.path}: ${other}, tagged by this run at ${commit} after the push's head, is its own push's run's to publish`);

  const runsOf = actionsRuns({
    apiUrl: process.env.GITHUB_API_URL || 'https://api.github.com',
    token: process.env.GITHUB_TOKEN,
    repository: args.repo,
    workflow: args.workflow,
  });
  const settled = await earlierPublication(earlier, runsOf);
  for (const release of settled) {
    const publisher = release.runs?.find(run => run.publishes);
    if (publisher) console.log(`${args.path}: ${release.tag}, tagged by this run at ${release.commit} before the push, is run ${publisher.id}'s to publish (${publisher.state})`);
  }
  const unpublished = unpublishedEarlier(settled);
  for (const release of unpublished) console.log(`${args.path}: ${release.tag}, tagged by this run at ${release.commit} before the push, has no run that publishes it; unpublished fails naming it`);
  const refusals = [
    ...refused.map(release => refusal(release, { path: args.path, repository: args.repo, head })),
    ...unpublished.map(release => earlierRefusal(release, { repository: args.repo, workflow: args.workflow })),
  ];

  const file = process.env.GITHUB_OUTPUT;
  if (!file) return;
  const output = new Output(text => fs.appendFileSync(file, text));
  output.set('tag', tag);
  output.set('refusals', refusals.join('\n'));
}

try {
  await main();
} catch (err) {
  console.error(`select-publication failed: ${err.message ?? err}`);
  process.exitCode = 2;
}
