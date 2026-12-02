// A push's last word on its release of a path (publication.mjs,
// checkPublished): the release tagged at the push's commit, as the remote's
// tags are now, is published by this run or on the registry already, or
// the command fails naming the dispatch that publishes it. The
// release-please workflow's published job runs it after everything else,
// whatever ran.
//
//   node tools/release-please/check-published.mjs --path quarry --package @ashtonian/quarry --commit <sha> --publish-result <result>
import { parseArgs } from 'node:util';
import { PUBLIC_REGISTRY, registryHasVersion } from '../check-quarry-sdk-registry.mjs';
import { annotation } from './outputs.mjs';
import { checkPublished, remoteReleaseTags } from './publication.mjs';

const RESULTS = ['success', 'failure', 'cancelled', 'skipped', ''];

function parseOptions() {
  const { values } = parseArgs({
    options: {
      path: { type: 'string' },
      package: { type: 'string' },
      commit: { type: 'string' },
      'publish-result': { type: 'string' },
      remote: { type: 'string', default: 'origin' },
      checkout: { type: 'string', default: '.' },
      registry: { type: 'string', default: PUBLIC_REGISTRY },
      repo: { type: 'string', default: process.env.GITHUB_REPOSITORY },
    },
  });
  if (!values.path || !values.package || !values.commit || values['publish-result'] === undefined) {
    throw new Error('give --path <release path>, --package <npm package>, --commit <sha> and --publish-result <the publish job\'s result>');
  }
  if (!/^[0-9a-f]{40}$/.test(values.commit)) throw new Error(`--commit takes a full commit SHA, not ${JSON.stringify(values.commit)}`);
  if (!RESULTS.includes(values['publish-result'])) {
    throw new Error(`--publish-result takes ${RESULTS.filter(Boolean).join(', ')} or empty, not ${JSON.stringify(values['publish-result'])}`);
  }
  if (!values.repo) throw new Error('give --repo owner/name, or run under GitHub Actions');
  return values;
}

async function main() {
  const args = parseOptions();
  const { ok, message } = await checkPublished({
    path: args.path,
    commit: args.commit,
    tags: remoteReleaseTags(args.checkout, { path: args.path, remote: args.remote }),
    publishResult: args['publish-result'],
    hasVersion: version => registryHasVersion({ name: args.package, version }, { registry: args.registry }),
    repository: args.repo,
  });
  if (ok) {
    console.log(message);
    return;
  }
  console.log(annotation('error', 'Quarry release not published', message));
  process.exitCode = 1;
}

try {
  await main();
} catch (err) {
  console.error(`check-published failed: ${err.message ?? err}`);
  process.exitCode = 2;
}
