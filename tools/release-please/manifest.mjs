// release-please's Manifest as the runner runs it.
import { Manifest } from 'release-please';
import { GO_WORK_SUM, GoWorkSumPlugin, registerGoWorkSum } from './go-work-sum.mjs';
import { FIRST_PARENT, FirstParentPlugin, registerFirstParent, runnerPlugins } from './plugin.mjs';
import { installReleaseBody } from './release-body.mjs';

// runnerManifest loads branch's config and manifest files with the runner's
// release PR body handling and plugins: first-parent over history, every
// plugin in runnerPlugins' order, and warn(type) for one the config does not
// name. Each phase of a run loads it afresh, as release-please-action does:
// creating the releases changes what the release PR holds.
export async function runnerManifest(github, branch, { configFile, manifestFile, history, warn }) {
  installReleaseBody();
  registerFirstParent(history);
  registerGoWorkSum();
  const loaded = await Manifest.fromManifest(github, branch, configFile, manifestFile);
  // The config names the plugins so the stock action refuses it; a config
  // that does not still gets them.
  loaded.plugins = runnerPlugins(loaded.plugins, {
    [FIRST_PARENT]: () => new FirstParentPlugin(github, branch, loaded.repositoryConfig, history),
    [GO_WORK_SUM]: () => new GoWorkSumPlugin(github, branch, loaded.repositoryConfig),
  }, warn);
  return loaded;
}
