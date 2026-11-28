import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import { releaseTitle } from './release-sums.mjs';

const root = new URL('../../', import.meta.url);
const read = path => fs.readFileSync(new URL(path, root), 'utf8');
const config = JSON.parse(read('release-please-config.json'));

// ci.yml skips a release commit's push and release-please.yml runs CI on it
// once it is tagged (tools/test_ci_release_commit.py). Both know the commit by
// its subject, which starts with the release PR's title: the title
// release-please's merge plugin renders for the combined PR on the branch the
// workflows run on, which check-release-sums.mjs knows a release PR's head by.
test('the workflows know a release commit by the release PR title release-please writes', () => {
  const [, branch] = read('.github/workflows/release-please.yml').match(/^ {2}push:\n {4}branches: \[(\w+)\]$/m);
  const title = releaseTitle(config, branch);
  const releaseCommit = `startsWith(github.event.head_commit.message, '${title}')`;
  for (const workflow of ['ci.yml', 'release-please.yml']) {
    assert.ok(read(`.github/workflows/${workflow}`).includes(releaseCommit), `${workflow} tests ${releaseCommit}`);
  }
});
