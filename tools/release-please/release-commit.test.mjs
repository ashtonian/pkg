import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import { MANIFEST_PULL_REQUEST_TITLE_PATTERN } from 'release-please/build/src/manifest.js';
import { PullRequestTitle } from 'release-please/build/src/util/pull-request-title.js';

const root = new URL('../../', import.meta.url);
const read = path => fs.readFileSync(new URL(path, root), 'utf8');
const config = JSON.parse(read('release-please-config.json'));

// ci.yml skips a release commit's push and release-please.yml runs CI on it
// once its tags are served (tools/test_ci_release_commit.py). Both know the
// commit by its subject, which starts with the release PR's title: the title
// release-please's merge plugin renders for the combined PR on the branch the
// workflows run on.
test('the workflows know a release commit by the release PR title release-please writes', () => {
  const [, branch] = read('.github/workflows/release-please.yml').match(/^ {2}push:\n {4}branches: \[(\w+)\]$/m);
  const title = PullRequestTitle.ofComponentTargetBranchVersion(
    undefined, branch, undefined,
    config['group-pull-request-title-pattern'] ?? MANIFEST_PULL_REQUEST_TITLE_PATTERN,
    config['component-no-space'],
  ).toString();
  const releaseCommit = `startsWith(github.event.head_commit.message, '${title}')`;
  for (const workflow of ['ci.yml', 'release-please.yml']) {
    assert.ok(read(`.github/workflows/${workflow}`).includes(releaseCommit), `${workflow} tests ${releaseCommit}`);
  }
});
