"""A release commit's CI runs once the module versions it requires are served.
The commit raises the repository's requirements on its own modules to the
versions its release tags, so ci.yml skips the commit's push, and
release-please.yml runs ci.yml on it after tagging, once the module proxy and
checksum database serve every Go module version tagged on it
(tools/released_modules.py)."""
import contextlib
import http.server
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import threading
import unittest
import zipfile

import released_modules as rm

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = ROOT / ".github/workflows"
CI = (WORKFLOWS / "ci.yml").read_text()
RELEASE = (WORKFLOWS / "release-please.yml").read_text()
CONFIG = json.loads((ROOT / "release-please-config.json").read_text())


def job(workflow, name):
    """The text of one job of a workflow."""
    return re.split(r"\n  (?=[a-z-]+:\n)", workflow.split(f"\n  {name}:\n", 1)[1], maxsplit=1)[0]


def jobs(workflow):
    return re.findall(r"^  ([a-z-]+):\n", workflow.split("\njobs:\n", 1)[1], re.M)


def gate(workflow, name):
    """A job's if, unquoted: a double-quoted one holds no escapes."""
    return re.search(r'^    if: "?(.+?)"?$', job(workflow, name), re.M)[1]


def needs(workflow, name):
    listed = re.search(r"^    needs: (.+)$", job(workflow, name), re.M)
    return [] if listed is None else listed[1].strip("[]").replace(" ", "").split(",")


def minutes(text):
    return int(re.search(r"timeout-minutes: (\d+)", text)[1])


def permissions(text):
    """The permissions block directly under a workflow (indent 0) or a job (4)."""
    block = re.search(r"^( *)permissions:\n((?:\1  [a-z-]+: [a-z]+\n)+)", text, re.M)
    return dict(line.strip().split(": ") for line in block[2].splitlines())


RELEASE_COMMIT = "startsWith(github.event.head_commit.message, 'chore: release main')"


class ReleaseCommitCI(unittest.TestCase):
    def test_ci_skips_a_release_commits_push_and_nothing_else(self):
        skip = f" && (inputs.release || github.event_name != 'push' || !{RELEASE_COMMIT})"
        self.assertTrue(gate(CI, "scope").endswith(skip))
        # Skipping the scope skips the run: every other job needs it.
        for name in jobs(CI):
            if name != "scope":
                with self.subTest(job=name):
                    self.assertIn("scope", needs(CI, name))
        release = CI.split("\n      release:\n", 1)[1].split("\n    secrets:\n", 1)[0]
        self.assertIn("type: boolean", release)
        self.assertIn("default: false", release)

    def test_the_release_commits_run_is_never_replaced_by_a_newer_push(self):
        group = re.search(r"^  group: (.+)$", CI, re.M)[1]
        self.assertEqual(group, "ci-${{ github.event_name }}-${{ (github.event_name == 'workflow_dispatch' || inputs.release) && github.run_id || github.ref }}")

    def test_release_please_runs_ci_on_the_release_commit_once_its_modules_are_served(self):
        on_release_commit = f"github.actor_id == '4212452' && github.event_name == 'push' && {RELEASE_COMMIT}"
        self.assertEqual(gate(RELEASE, "released-modules"), on_release_commit)
        self.assertEqual(gate(RELEASE, "ci"), on_release_commit)
        self.assertEqual(needs(RELEASE, "released-modules"), ["release-please"])
        self.assertEqual(needs(RELEASE, "ci"), ["release-please", "released-modules"])

        wait = job(RELEASE, "released-modules")
        self.assertIn("run: python3 -B tools/released_modules.py", wait)
        # The module proxy CI's jobs read: the same runners and the same setup.
        scope = job(CI, "scope")
        self.assertIn(re.search(r"runs-on: .+", scope)[0], wait)
        setup = re.search(r"uses: ashtonian/go-ci-actions@\S+ # \S+", scope)[0]
        self.assertIn(setup, wait)
        step = wait.split("- name: Wait until", 1)[1]
        self.assertGreater(minutes(wait), minutes(step))
        self.assertGreater(minutes(step) * 60, rm.DEFAULT_WAIT_SECONDS + rm.DEFAULT_ATTEMPT_SECONDS)

        ci = job(RELEASE, "ci")
        self.assertIn("uses: ./.github/workflows/ci.yml", ci)
        self.assertIn("      release: true\n", ci)
        self.assertEqual(permissions(ci), permissions(CI))
        declared = re.findall(r"^      ([A-Z_]+):\n        required: true$", CI, re.M)
        self.assertTrue(declared)
        for secret in declared:
            with self.subTest(secret=secret):
                self.assertIn(f"      {secret}: ${{{{ secrets.{secret} }}}}\n", ci)

    def test_a_release_commit_is_the_merge_of_the_release_pull_request(self):
        # The merge's subject starts with the release pull request's title,
        # which release-please renders from its default pattern for the
        # branch the workflows run on; release-commit.test.mjs renders it.
        self.assertFalse(CONFIG["separate-pull-requests"])
        self.assertNotIn("group-pull-request-title-pattern", CONFIG)
        self.assertIn("branches: [main]", RELEASE.split("\njobs:\n", 1)[0])


class Proxy(http.server.ThreadingHTTPServer):
    """A GOPROXY serving v1.0.0 of each of its modules. A module named in
    unserved answers its first that many .info requests as proxy.golang.org
    answers a version it has not seen; status, when set, answers every
    request."""

    def __init__(self, modules, unserved=None, status=None):
        super().__init__(("127.0.0.1", 0), ProxyHandler)
        self.modules, self.unserved, self.status = modules, dict(unserved or {}), status
        self.info_requests = {module: 0 for module in modules}
        threading.Thread(target=self.serve_forever, daemon=True).start()

    @property
    def url(self):
        return f"http://127.0.0.1:{self.server_address[1]}"

    def stop(self):
        self.shutdown()
        self.server_close()


class ProxyHandler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        module, _, file = self.path.lstrip("/").partition("/@v/")
        proxy = self.server
        if module not in proxy.modules or not file.startswith("v1.0.0."):
            return self.answer(404, f"not found: {module}: no such module")
        kind = file.removeprefix("v1.0.0.")
        if kind == "info":
            proxy.info_requests[module] += 1
        if proxy.status:
            return self.answer(proxy.status, "proxy failure")
        if kind == "info" and proxy.unserved.get(module, 0) > 0:
            proxy.unserved[module] -= 1
            return self.answer(404, f"not found: {module}@v1.0.0: invalid version: unknown revision v1.0.0")
        if kind == "info":
            return self.answer(200, json.dumps({"Version": "v1.0.0", "Time": "2026-01-01T00:00:00Z"}))
        if kind == "mod":
            return self.answer(200, f"module {module}\n")
        if kind == "zip":
            archive = io.BytesIO()
            with zipfile.ZipFile(archive, "w") as z:
                z.writestr(f"{module}@v1.0.0/go.mod", f"module {module}\n")
            return self.answer(200, archive.getvalue())
        return self.answer(404, "not found")

    def answer(self, status, body):
        data = body if isinstance(body, bytes) else body.encode()
        self.send_response(status)
        # The go command quotes a plain-text error body, as proxy.golang.org sends.
        if status != 200:
            self.send_header("Content-Type", "text/plain; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


class Clock:
    """A clock that moves only when the wait sleeps."""

    def __init__(self):
        self.now, self.sleeps = 0.0, []

    def __call__(self):
        return self.now

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.now += seconds


def go_env(proxy):
    """The go command's environment for proxy alone, with no checksum
    database: the probe reads them as CI configures them."""
    env = {k: v for k, v in os.environ.items() if not k.startswith("GO") or k in ("GOROOT", "GOTOOLCHAIN")}
    return dict(env, GOPROXY=proxy.url, GOSUMDB="off", GOTOOLCHAIN="local", GOPATH=tempfile.gettempdir())


class ReleasedModulesWait(unittest.TestCase):
    def serve(self, modules, **kwargs):
        proxy = Proxy(modules, **kwargs)
        self.addCleanup(proxy.stop)
        return proxy

    def wait(self, proxy, modules, bound):
        clock = Clock()
        env = go_env(proxy)
        unserved = rm.wait([rm.Module(m, "v1.0.0") for m in modules], bound,
                           lambda module: rm.download(module, 60, env), clock=clock, sleep=clock.sleep, log=lambda _: None)
        return unserved, clock.sleeps

    def test_each_version_is_waited_for_until_the_proxy_serves_it(self):
        proxy = self.serve(["example.com/a", "example.com/b"], unserved={"example.com/b": 2})
        unserved, sleeps = self.wait(proxy, ["example.com/a", "example.com/b"], 600)
        self.assertEqual(unserved, {})
        self.assertEqual(sleeps, [5, 10])
        self.assertEqual(proxy.info_requests, {"example.com/a": 1, "example.com/b": 3})

    def test_a_version_never_served_fails_once_no_attempt_fits_the_bound(self):
        proxy = self.serve(["example.com/a"], unserved={"example.com/a": 1000})
        unserved, sleeps = self.wait(proxy, ["example.com/a"], 100)
        self.assertEqual(sleeps, [5, 10, 20, 30, 30])
        failure = unserved[rm.Module("example.com/a", "v1.0.0")]
        self.assertTrue(failure.not_served)
        self.assertIn("404 Not Found", failure.error)
        self.assertIn("unknown revision v1.0.0", failure.error)

    def test_any_other_failure_stops_the_wait_at_once(self):
        proxy = self.serve(["example.com/a"], status=500)
        unserved, sleeps = self.wait(proxy, ["example.com/a"], 600)
        self.assertEqual(sleeps, [])
        failure = unserved[rm.Module("example.com/a", "v1.0.0")]
        self.assertFalse(failure.not_served)
        self.assertIn("500 Internal Server Error", failure.error)


class TaggedModules(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.origin, self.repo = Path(tmp.name, "origin.git"), Path(tmp.name, "work")
        self.env = dict(os.environ, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1",
                        GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.com",
                        GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@example.com")
        self.git(tmp.name, "init", "-q", "--bare", str(self.origin))
        self.git(tmp.name, "clone", "-q", str(self.origin), str(self.repo))
        self.write("a/go.mod", "module example.com/r/a\n\ngo 1.27\n")
        self.write("b/go.mod", "// The second major version.\nmodule \"example.com/r/b/v2\"\n")
        self.write("docs/guide.md", "no module\n")
        self.commit("first")
        self.tag("a/v0.9.0")
        self.write("a/a.go", "package a\n")
        self.commit("release")

    def git(self, cwd, *args):
        subprocess.run(["git", "-C", str(cwd), *args], check=True, capture_output=True, env=self.env)

    def write(self, name, text):
        path = self.repo / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def commit(self, message):
        self.git(self.repo, "add", "-A")
        self.git(self.repo, "commit", "-q", "-m", message)
        self.git(self.repo, "push", "-q", "origin", "HEAD")

    def tag(self, name, *args, push=True):
        self.git(self.repo, "tag", *args, name)
        if push:
            self.git(self.repo, "push", "-q", "origin", f"refs/tags/{name}")

    def test_the_module_versions_tagged_on_head_in_origin(self):
        self.tag("a/v1.0.0")
        self.tag("b/v2.1.0", "-a", "-m", "annotated")
        self.tag("docs/v1.0.0")
        self.tag("v1.0.0")
        self.tag("a/v1.1")
        self.tag("a/v1.2.0+meta")
        self.tag("a/latest")
        self.tag("b/v2.2.0", push=False)
        self.assertEqual(rm.tagged_modules(self.repo),
                         [rm.Module("example.com/r/a", "v1.0.0"), rm.Module("example.com/r/b/v2", "v2.1.0")])

    def test_main_waits_for_each_module_tagged_on_head(self):
        self.tag("a/v1.0.0")
        proxy = Proxy(["example.com/r/a"])
        self.addCleanup(proxy.stop)
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = rm.main(["released_modules.py"], go_env(proxy), self.repo)
        self.assertEqual(code, 0, err.getvalue())
        self.assertIn("example.com/r/a@v1.0.0: served", out.getvalue())
        self.assertEqual(proxy.info_requests, {"example.com/r/a": 1})

    def test_main_refuses_a_bound_that_is_not_whole_seconds(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            code = rm.main(["released_modules.py"], {rm.WAIT_ENV: "10m"}, self.repo)
        self.assertEqual(code, 2)
        self.assertIn(f"{rm.WAIT_ENV} must be whole seconds", err.getvalue())


if __name__ == "__main__":
    unittest.main()
