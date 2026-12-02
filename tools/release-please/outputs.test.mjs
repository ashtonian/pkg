import assert from 'node:assert/strict';
import test from 'node:test';
import { Output, outputPullRequests, outputReleases } from './outputs.mjs';

// collect parses what Output appends back into key → value.
function collect() {
  const values = {};
  const output = new Output(text => {
    const [, key, delimiter, value] = text.match(/^(.+?)<<(ghadelimiter_[0-9a-f-]+)\n([\s\S]*)\n\2\n$/);
    assert.ok(delimiter);
    values[key] = value;
  });
  return { output, values };
}

test("a created release's fields are written under the action's names", () => {
  const { output, values } = collect();
  outputReleases(output, [
    undefined,
    { path: 'quarry', tagName: 'quarry/v0.15.0', version: '0.15.0', sha: 'a'.repeat(40), notes: 'notes', url: 'https://example.com/r', uploadUrl: 'u', name: undefined, draft: false },
    { path: 'quarry/quarrypgx', tagName: 'quarry/quarrypgx/v0.15.0', version: '0.15.0', sha: 'a'.repeat(40) },
  ]);

  assert.equal(values.releases_created, 'true');
  assert.equal(values.paths_released, '["quarry","quarry/quarrypgx"]');
  assert.equal(values.release_shas, JSON.stringify(['a'.repeat(40)]), 'each tagged commit once');
  assert.equal(values['quarry--sha'], 'a'.repeat(40));
  assert.equal(values['quarry--release_created'], 'true');
  assert.equal(values['quarry--tag_name'], 'quarry/v0.15.0');
  assert.equal(values['quarry--body'], 'notes');
  assert.equal(values['quarry--html_url'], 'https://example.com/r');
  assert.equal(values['quarry--name'], '', 'an absent field is empty, as @actions/core writes it');
  assert.equal(values['quarry--draft'], 'false');
});

test('no release and no pull request', () => {
  const { output, values } = collect();
  outputReleases(output, []);
  outputPullRequests(output, [undefined]);
  assert.deepEqual(values, { releases_created: 'false', paths_released: '[]', release_shas: '[]', prs_created: 'false' });
});

test('a multiline value survives the delimiter', () => {
  const { output, values } = collect();
  output.set('body', 'line one\nline two');
  assert.equal(values.body, 'line one\nline two');
});
