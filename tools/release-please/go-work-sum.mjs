// The go-work-sum plugin, named in release-please-config.json's plugins. A
// release pull request raises workspace modules' requirements on modules it
// releases (the provider modules' parse requirement). In workspace mode the
// go command checks the go.mod of each required version, and records its
// checksum in go.work.sum when no workspace module's go.sum holds it, which
// none can for a version not yet tagged unless it was written by hand: every
// build after the release would change go.work.sum. The plugin adds those
// checksums to the release pull request, computed from each released module's
// go.mod as the pull request leaves it, which is the go.mod its tag serves:
// the release tags the pull request's merge. A version a workspace go.sum
// holds gets no line, as the go command writes none.
import { posix } from 'node:path';
import { registerPlugin } from 'release-please';
import { FileNotFoundError } from 'release-please/build/src/errors/index.js';
import { ManifestPlugin } from 'release-please/build/src/plugin.js';
import { mergeUpdates } from 'release-please/build/src/updaters/composite.js';
import { readGoSum, writeGoSum } from './gomod.mjs';
import { WORKSPACE_SUMS, requiredSums } from './release-sums.mjs';

export const GO_WORK_SUM = 'go-work-sum';

export class GoWorkSumPlugin extends ManifestPlugin {
  // run sees every candidate's updates, which the merge plugin, the one that
  // runs after it, concatenates into the release pull request's. The runner
  // places this plugin last among the others, so no later one adds to them.
  async run(candidates) {
    if (candidates.length === 0) return candidates;
    const separate = candidates.filter(candidate => candidate.config.separatePullRequests).map(candidate => candidate.path);
    if (separate.length > 0) {
      throw new Error(`${GO_WORK_SUM}: ${separate.join(', ')} release in separate pull requests; the plugin needs one release pull request for every module`);
    }
    const sums = await this.releaseSums(candidates);
    if (sums.length > 0) {
      candidates[0].pullRequest.updates.push({ path: WORKSPACE_SUMS, createIfMissing: true, updater: new GoWorkSum(sums) });
    }
    return candidates;
  }

  // releaseSums is requiredSums over the files as the release pull request
  // leaves them.
  async releaseSums(candidates) {
    const updates = new Map(mergeUpdates(candidates.flatMap(candidate => candidate.pullRequest.updates)).map(update => [posix.normalize(update.path), update]));
    const releases = candidates.filter(({ pullRequest }) => pullRequest.version).map(({ path, pullRequest }) => ({ path, version: pullRequest.version.toString() }));
    return requiredSums(path => this.finalContent(path, updates.get(path)), releases);
  }

  // finalContent is a file as the release pull request leaves it: the target
  // branch's, through the pull request's updates for it, as release-please's
  // buildChangeSet writes it. undefined is a file the pull request leaves
  // absent.
  async finalContent(path, update) {
    let content;
    try {
      const file = await this.github.getFileContentsOnBranch(path, this.targetBranch);
      content = Buffer.from(file.content, 'base64').toString('utf8');
    } catch (err) {
      if (!(err instanceof FileNotFoundError)) throw err;
      if (!update?.createIfMissing) return undefined;
    }
    if (update === undefined) return content;
    // buildChangeSet writes no change for an empty result.
    return update.updater.updateContent(content, this.logger) || content;
  }
}

// GoWorkSum sets go.work.sum's checksums for its module versions, replacing
// any the file holds for them, removes the lines of a version a workspace
// go.sum holds (requiredSums' heldIn), and keeps every other line. It writes
// the file as the go command writes it.
export class GoWorkSum {
  constructor(sums) {
    this.sums = sums;
  }

  updateContent(content) {
    const entries = readGoSum(content ?? '', WORKSPACE_SUMS);
    for (const { path, version, sum, heldIn } of this.sums) {
      const key = `${path} ${version}`;
      if (heldIn === undefined) entries.set(key, { path, version, sums: [sum] });
      else entries.delete(key);
    }
    return writeGoSum(entries);
  }
}

export function registerGoWorkSum() {
  registerPlugin(GO_WORK_SUM, options => new GoWorkSumPlugin(options.github, options.targetBranch, options.repositoryConfig, options.logger));
}
