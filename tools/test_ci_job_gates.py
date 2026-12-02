"""Job gates, evaluated as Actions evaluates them (ci_expressions.py). A gate
without a status function runs only after every job it needs succeeded. One
that calls always(), cancelled(), failure() or success() can run after a job
it needs failed or was skipped, so each such gate is listed here with the
upstream results it runs after. The one step condition that calls one is
always() on a step stopping a database server its job started, so no server
outlives a failed job on the runner's docker; each is listed too, and no
other condition calls one."""
from pathlib import Path
import itertools
import json
import re
import unittest

from ci_expressions import calls_status, evaluate, job_runs, parse
from ci_workflows import conditions, gate, job, jobs, needs, stop_steps, upstream

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = {path.name: path.read_text() for path in sorted((ROOT / ".github/workflows").glob("*.yml"))}
ACTIONS = {str(path.relative_to(ROOT)): path.read_text() for path in sorted((ROOT / ".github/actions").glob("*/action.yml"))}
CI = WORKFLOWS["ci.yml"]
RELEASE = WORKFLOWS["release-please.yml"]
RELEASE_PR = WORKFLOWS["release-pr.yml"]
OWNER = "4212452"
REPOSITORY = "ashtonian/pkg"

# The gates that run after a failed or skipped upstream job, by design.
STATUS_GATES = {
    ("ci.yml", "accepted"),
    ("release-please.yml", "release-sums"),
    ("release-please.yml", "ci"),
    ("release-please.yml", "publish"),
    ("release-please.yml", "unpublished"),
    ("release-please.yml", "published"),
}
RESULTS = ("success", "failure", "cancelled", "skipped")

# The steps that run whatever the steps before them did: each stops a
# database server its job started (tools/db-up.sh, through make).
STOP_STEPS = {
    ("ci.yml", "quarry-cockroach", "quarry-cockroach-down"),
    ("ci.yml", "quarry-example", "quarry-postgres-down"),
    ("ci.yml", "quarry-example", "quarry-cockroach-down"),
    ("ci.yml", "quarry-benchmarks", "quarry-cockroach-down"),
}


def context(event, results, outputs=None, actor=OWNER, payload=None):
    outputs = outputs or {}
    return {
        "github": {"actor_id": actor, "event_name": event, "event": payload or {}, "repository": REPOSITORY},
        "needs": {name: {"result": result, "outputs": outputs.get(name, {})} for name, result in results.items()},
        "inputs": {},
        "vars": {},
    }


def simulate(workflow, event, outcomes=None, cancelled=False, **kwargs):
    """Each job's result in a run of the workflow, in the order the jobs
    need each other: a job that runs ends with its outcome (success unless
    outcomes says otherwise), and one whose gate is false is skipped."""
    results, pending = {}, list(jobs(workflow))
    while pending:
        name = next(name for name in pending if all(other in results for other in needs(workflow, name)))
        pending.remove(name)
        ancestors = {other: results[other] for other in upstream(workflow, name)}
        direct = {other: results[other] for other in needs(workflow, name)}
        ran = job_runs(gate(workflow, name), context(event, direct, **kwargs), ancestors, cancelled)
        results[name] = (outcomes or {}).get(name, "success") if ran else "skipped"
    return results


def runs(workflow, name, event, results, cancelled=False, **kwargs):
    """Whether the job runs, given each upstream job's result (missing:
    success) and the event."""
    ancestors = {other: results.get(other, "success") for other in upstream(workflow, name)}
    direct = {other: ancestors[other] for other in needs(workflow, name)}
    return job_runs(gate(workflow, name), context(event, direct, **kwargs), ancestors, cancelled)


class StatusFunctions(unittest.TestCase):
    def test_only_the_listed_gates_call_a_status_function(self):
        calling = {
            (file, name)
            for file, text in WORKFLOWS.items()
            for name in jobs(text)
            if gate(text, name) is not None and calls_status(parse(gate(text, name)))
        }
        self.assertEqual(calling, STATUS_GATES)
        # Nor does any step's, in a workflow or a composite action, but the
        # always() of each step that stops a server.
        stops = {(file, name, target) for file, text in WORKFLOWS.items() for name, target in stop_steps(text)}
        self.assertEqual(stops, STOP_STEPS)
        job_gates = {gate(WORKFLOWS[file], name) for file, name in STATUS_GATES}
        for file, text in {**WORKFLOWS, **ACTIONS}.items():
            calling = [condition for condition in conditions(text) if condition not in job_gates and calls_status(parse(condition))]
            with self.subTest(file=file):
                self.assertEqual(calling, ["always()"] * len({stop for stop in STOP_STEPS if stop[0] == file}))

    def test_every_other_job_needs_every_upstream_success(self):
        for file, text in WORKFLOWS.items():
            for name in jobs(text):
                if (file, name) in STATUS_GATES or not upstream(text, name):
                    continue
                for other, result in itertools.product(upstream(text, name), ("failure", "cancelled", "skipped")):
                    with self.subTest(file=file, job=name, upstream=other, result=result):
                        for event in ("push", "pull_request", "workflow_dispatch"):
                            self.assertFalse(runs(text, name, event, {other: result}))


class ReleaseGates(unittest.TestCase):
    TAGGED = {"sdk-release": {"tag": "quarry/v1.2.3", "refusals": ""}}
    REFUSED = {"sdk-release": {"tag": "", "refusals": "quarry/v1.2.2 is not published: …"}}

    def push(self, outcomes=None, outputs=TAGGED, cancelled=False):
        return simulate(RELEASE, "push", outcomes, cancelled, outputs=outputs)

    def test_a_push_job_runs_on_the_owners_pushes_alone(self):
        for name in jobs(RELEASE):
            with self.subTest(job=name):
                self.assertFalse(runs(RELEASE, name, "push", {}, actor="1", outputs=self.REFUSED))
                if name != "publish":
                    self.assertFalse(runs(RELEASE, name, "workflow_dispatch", {}, outputs=self.REFUSED))

    def test_release_sums_runs_after_release_please_whatever_its_result(self):
        for outcome in ("success", "failure"):
            with self.subTest(outcome=outcome):
                self.assertEqual(self.push({"release-please": outcome})["release-sums"], "success")
        self.assertEqual(self.push(cancelled=True)["release-sums"], "skipped")
        self.assertEqual(simulate(RELEASE, "workflow_dispatch")["release-sums"], "skipped")

    def test_every_push_runs_ci_after_its_tags_and_go_work_sum(self):
        self.assertEqual(self.push()["ci"], "success")
        self.assertEqual(self.push(outputs={})["ci"], "success")
        for name, result in itertools.product(("release-please", "release-sums"), ("failure", "cancelled")):
            with self.subTest(upstream=name, result=result):
                self.assertFalse(runs(RELEASE, "ci", "push", {name: result}))
        self.assertFalse(runs(RELEASE, "ci", "push", {}, cancelled=True))

    def test_a_failed_selection_runs_ci_as_a_push_that_publishes_nothing(self):
        self.assertEqual(self.push({"sdk-release": "failure"}, outputs={})["ci"], "success")
        publishes = re.search(r"^      publishes: (.+)$", job(RELEASE, "ci"), re.M)[1]
        for outputs, want in ((self.TAGGED, True), ({}, False), (self.REFUSED, False)):
            with self.subTest(outputs=outputs):
                self.assertIs(evaluate(publishes, context("push", {"sdk-release": "success"}, outputs)), want)

    def test_a_push_publishes_only_after_its_selection_and_its_ci_passed(self):
        self.assertEqual(self.push()["publish"], "success")
        self.assertEqual(self.push(outputs={"sdk-release": {"tag": ""}})["publish"], "skipped")
        for name in ("release-please", "release-sums", "sdk-release", "ci"):
            with self.subTest(failed=name):
                self.assertEqual(self.push({name: "failure"})["publish"], "skipped")
        # ci replaced by a newer push's ends cancelled while cancelled()
        # stays false here (runs 46199840458 and 46199840477), so its result
        # skips it; the run cancelled by hand makes cancelled() true.
        for cancelled in (False, True):
            self.assertFalse(runs(RELEASE, "publish", "push", {"ci": "cancelled"}, cancelled, outputs=self.TAGGED))
        self.assertFalse(runs(RELEASE, "publish", "push", {}, cancelled=True, outputs=self.TAGGED))

    def test_a_release_no_run_publishes_fails_the_push_whatever_else_the_run_did(self):
        run = self.push(outputs={"sdk-release": {"tag": "quarry/v1.2.4", "refusals": "quarry/v1.2.3 is not published: …"}})
        self.assertEqual((run["unpublished"], run["publish"]), ("success", "success"))
        self.assertEqual(self.push()["unpublished"], "skipped")
        self.assertEqual(self.push({"sdk-release": "failure"}, outputs=self.REFUSED)["unpublished"], "skipped")
        # Once sdk-release has refused one, neither a job cancelled elsewhere
        # in the run, which leaves cancelled() false, nor the run cancelled
        # by hand, which makes it true, hides the refusal.
        for cancelled in (False, True):
            with self.subTest(cancelled=cancelled):
                self.assertTrue(runs(RELEASE, "unpublished", "push", {"sdk-release": "success"}, cancelled, outputs=self.REFUSED))

    def test_every_push_ends_with_its_releases_last_word_after_everything_that_publishes(self):
        self.assertEqual(set(upstream(RELEASE, "published")), set(jobs(RELEASE)) - {"published", "unpublished"})
        for name, result, cancelled in itertools.product(upstream(RELEASE, "published"), RESULTS, (False, True)):
            with self.subTest(upstream=name, result=result, cancelled=cancelled):
                self.assertTrue(runs(RELEASE, "published", "push", {name: result}, cancelled))
        self.assertEqual(self.push(cancelled=True)["published"], "success")

    def test_a_dispatch_publishes_a_released_tag_without_the_push_jobs(self):
        run = simulate(RELEASE, "workflow_dispatch")
        self.assertEqual({name for name, result in run.items() if result != "skipped"}, {"publish"})
        self.assertEqual(simulate(RELEASE, "workflow_dispatch", cancelled=True)["publish"], "skipped")


class CancelledJob(unittest.TestCase):
    """A job that a newer run replaces in its concurrency group ends
    cancelled while cancelled() stays false in the rest of its run, whether
    the group is the job's or a workflow it calls (the second probe,
    2026-11-28: runs 46199840458 and 46199840477). A gate that calls always()
    or !cancelled() then runs unless it reads that job's result, so each gate
    is held to what it does after any job of its run ends so."""

    # A push whose head is tagged and whose run refuses an earlier release.
    OUTPUTS = {"sdk-release": {"tag": "quarry/v1.2.3", "refusals": "quarry/v1.2.2 is not published: …"}}
    # For each job ending cancelled, the jobs a push's run then skips.
    SKIPPED = {
        "release-please": {"sdk-release", "ci", "publish", "unpublished"},
        # The release commits' go.work.sum was not checked: no ci, so no publish.
        "release-sums": {"ci", "publish"},
        # ci runs as a push that publishes nothing, as after a failed selection.
        "sdk-release": {"publish", "unpublished"},
        # A replaced ci: nothing publishes, and the refusal and the last word stand.
        "ci": {"publish"},
        "publish": set(),
        "unpublished": set(),
        "published": set(),
    }

    def test_each_release_gate_reads_the_result_of_a_cancelled_job_it_depends_on(self):
        self.assertEqual(set(self.SKIPPED), set(jobs(RELEASE)))
        for name, skipped in self.SKIPPED.items():
            with self.subTest(cancelled=name):
                run = simulate(RELEASE, "push", {name: "cancelled"}, outputs=self.OUTPUTS)
                self.assertEqual({job for job, result in run.items() if result == "skipped"}, skipped)
                self.assertEqual(run["published"], "success" if name != "published" else "cancelled")

    def test_acceptance_records_no_ci_run_any_job_of_which_ended_cancelled(self):
        # ci.yml's jobs share its workflow-level group, which replaces or
        # cancels a run whole; any of them can still end cancelled alone.
        every = {"scope": {"jobs": json.dumps(jobs(CI)), "selected": json.dumps(jobs(CI))}}
        owners = {"pull_request": {"user": {"id": int(OWNER)}, "head": {"repo": {"full_name": REPOSITORY}}}}
        # vulncheck runs on the nightly run alone.
        for event, idle in (("pull_request", {"quarry-benchmarks", "vulncheck"}), ("workflow_dispatch", {"vulncheck"})):
            ran = simulate(CI, event, outputs=every, payload=owners)
            self.assertEqual({job for job, result in ran.items() if result == "skipped"}, idle, event)
            for name in set(jobs(CI)) - idle - {"accepted"}:
                with self.subTest(event=event, cancelled=name):
                    run = simulate(CI, event, {name: "cancelled"}, outputs=every, payload=owners)
                    skipped = {job for job, result in run.items() if result == "skipped"} - idle
                    if name == "scope":
                        self.assertEqual(skipped, set(jobs(CI)) - idle - {"scope"})
                    else:
                        # accepted does not need quarry-benchmarks, which runs on
                        # pushes and dispatches alone.
                        self.assertEqual(skipped, {"accepted"} if name in needs(CI, "accepted") else set())

    def test_a_replaced_release_pr_leaves_every_other_job_alone(self):
        # Its run holds it alone; release-please.yml's runs do not hold it.
        self.assertEqual((jobs(RELEASE_PR), needs(RELEASE_PR, "release-pr")), (["release-pr"], []))
        self.assertNotIn("release-pr", jobs(RELEASE))


class ReleasePrGate(unittest.TestCase):
    @staticmethod
    def finished(event="push", actor=int(OWNER), conclusion="success"):
        """A release-please run's workflow_run payload, its actor's id a number."""
        return {"workflow_run": {"event": event, "actor": {"id": actor}, "conclusion": conclusion, "head_branch": "main"}}

    def test_the_release_pr_follows_every_push_run_of_the_pipeline_whatever_it_concluded(self):
        for conclusion in ("success", "failure", "cancelled", "skipped"):
            with self.subTest(conclusion=conclusion):
                self.assertTrue(runs(RELEASE_PR, "release-pr", "workflow_run", {}, payload=self.finished(conclusion=conclusion)))

    def test_a_dispatched_or_another_actors_run_leaves_the_release_pr_alone(self):
        self.assertFalse(runs(RELEASE_PR, "release-pr", "workflow_run", {}, payload=self.finished(event="workflow_dispatch")))
        self.assertFalse(runs(RELEASE_PR, "release-pr", "workflow_run", {}, payload=self.finished(actor=1)))


class AcceptanceGate(unittest.TestCase):
    def test_acceptance_records_a_run_whose_selected_jobs_all_passed(self):
        others = [name for name in needs(CI, "accepted") if name != "scope"]
        self.assertTrue(others)
        for event in ("pull_request", "workflow_dispatch"):
            with self.subTest(event=event):
                self.assertTrue(runs(CI, "accepted", event, {}))
                # A job the scope did not select is skipped, and that is a pass.
                self.assertTrue(runs(CI, "accepted", event, {name: "skipped" for name in others}))
                for name, result in itertools.product(others, ("failure", "cancelled")):
                    self.assertFalse(runs(CI, "accepted", event, {name: result}), (name, result))
                for result in ("failure", "cancelled", "skipped"):
                    self.assertFalse(runs(CI, "accepted", event, {"scope": result}), result)
                self.assertFalse(runs(CI, "accepted", event, {}, cancelled=True))
        self.assertFalse(runs(CI, "accepted", "push", {}))


if __name__ == "__main__":
    unittest.main()
