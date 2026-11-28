// The go-work-sum plugin, named in release-please-config.json's plugins. A
// release pull request raises workspace modules' requirements on modules it
// releases (the provider modules' parse requirement). In workspace mode the
// go command checks the go.mod of each required version, and records its
// checksum in go.work.sum when no workspace module's go.sum holds it, which
// none can for a version not yet tagged: every build after the release would
// change go.work.sum. The plugin adds those checksums to the release pull
// request, computed from each released module's go.mod as the pull request
// leaves it, which is the go.mod its tag serves: the release tags the pull
// request's merge.
import { posix } from 'node:path';
import { registerPlugin } from 'release-please';
import { FileNotFoundError } from 'release-please/build/src/errors/index.js';
import { ManifestPlugin } from 'release-please/build/src/plugin.js';
import { mergeUpdates } from 'release-please/build/src/updaters/composite.js';
import { goModSum, parseGoMod, parseGoWork, readGoSum, writeGoSum } from './gomod.mjs';

export const GO_WORK_SUM = 'go-work-sum';
const WORKSPACE = 'go.work';
const WORKSPACE_SUMS = 'go.work.sum';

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
    const sums = await this.requiredSums(candidates);
    if (sums.length > 0) {
      candidates[0].pullRequest.updates.push({ path: WORKSPACE_SUMS, createIfMissing: true, updater: new GoWorkSum(sums) });
    }
    return candidates;
  }

  // requiredSums returns a go.work.sum entry for each module version the
  // pull request releases that a workspace module's go.mod, as the pull
  // request leaves it, requires. A go.mod the pull request leaves unchanged
  // requires none of them: no workspace build succeeds while one requires an
  // untagged version. A module outside the workspace keeps its checksums in
  // its own go.sum.
  async requiredSums(candidates) {
    const updates = new Map(mergeUpdates(candidates.flatMap(candidate => candidate.pullRequest.updates)).map(update => [posix.normalize(update.path), update]));
    const read = path => this.finalContent(path, updates.get(path));
    const workspace = await read(WORKSPACE);
    if (workspace === undefined) return [];

    const released = new Map();
    for (const { path, pullRequest } of candidates) {
      if (!pullRequest.version) continue;
      const goMod = await read(posix.join(path, 'go.mod'));
      if (goMod === undefined) continue;
      released.set(parseGoMod(goMod).module, { version: `v${pullRequest.version}`, sum: goModSum(goMod) });
    }

    const sums = new Map();
    for (const dir of parseGoWork(workspace)) {
      const path = posix.join(dir, 'go.mod');
      if (path.startsWith('../') || posix.isAbsolute(path) || !updates.has(path)) continue;
      const goMod = await read(path);
      if (goMod === undefined) continue;
      for (const [module, version] of parseGoMod(goMod).requires) {
        const release = released.get(module);
        if (release?.version === version) sums.set(module, { path: module, version: `${version}/go.mod`, sum: release.sum });
      }
    }
    return [...sums.values()];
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
// any the file holds for them, and keeps every other line. It writes the file
// as the go command writes it.
export class GoWorkSum {
  constructor(sums) {
    this.sums = sums;
  }

  updateContent(content) {
    const entries = readGoSum(content ?? '', WORKSPACE_SUMS);
    for (const { path, version, sum } of this.sums) entries.set(`${path} ${version}`, { path, version, sums: [sum] });
    return writeGoSum(entries);
  }
}

export function registerGoWorkSum() {
  registerPlugin(GO_WORK_SUM, options => new GoWorkSumPlugin(options.github, options.targetBranch, options.repositoryConfig, options.logger));
}
