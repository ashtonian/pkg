import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import { MANIFEST_PULL_REQUEST_TITLE_PATTERN } from 'release-please/build/src/manifest.js';
import { PullRequestTitle } from 'release-please/build/src/util/pull-request-title.js';

const root = new URL('../../', import.meta.url);
const read = path => fs.readFileSync(new URL(path, root), 'utf8');
const config = JSON.parse(read('release-please-config.json'));

// releaseTitle is the release PR's title on branch, which release-please
// gives its commit and the merge's subject starts with: the one the merge
// plugin's PullRequestTitle.ofComponentTargetBranchVersion renders for the
// combined PR, built with a logger that drops its warnings about the
// pattern's unused parts.
function releaseTitle(config, branch) {
  return new PullRequestTitle({
    targetBranch: branch,
    pullRequestTitlePattern: config['group-pull-request-title-pattern'] ?? MANIFEST_PULL_REQUEST_TITLE_PATTERN,
    componentNoSpace: config['component-no-space'],
    logger: quiet,
  }).toString();
}

const quiet = { error() {}, warn() {}, info() {}, debug() {}, trace() {} };

// ci.yml skips a release commit's push and release-please.yml runs CI on it
// once it is tagged (tools/test_ci_release_commit.py). Both know the commit by
// its subject, which starts with the release PR's title: the title
// release-please's merge plugin renders for the combined PR on the branch the
// workflows run on.
test('the workflows know a release commit by the release PR title release-please writes', () => {
  const [, branch] = read('.github/workflows/release-please.yml').match(/^ {2}push:\n {4}branches: \[(\w+)\]$/m);
  const title = releaseTitle(config, branch);
  const releaseCommit = `startsWith(github.event.head_commit.message, '${title}')`;
  for (const workflow of ['ci.yml', 'release-please.yml']) {
    assert.ok(read(`.github/workflows/${workflow}`).includes(releaseCommit), `${workflow} tests ${releaseCommit}`);
  }
});
