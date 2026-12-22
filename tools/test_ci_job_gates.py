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
import unittest

from ci_expressions import calls_status, job_runs, parse
from ci_workflows import conditions, gate, jobs, needs, upstream

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = {path.name: path.read_text() for path in sorted((ROOT / ".github/workflows").glob("*.yml"))}
ACTIONS = {str(path.relative_to(ROOT)): path.read_text() for path in sorted((ROOT / ".github/actions").glob("*/action.yml"))}
CI = WORKFLOWS["ci.yml"]
RELEASE = WORKFLOWS["release-please.yml"]
RELEASE_PR = WORKFLOWS["release-pr.yml"]
OWNER = "4212452"
REPOSITORY = "ashtonian/pkg"
MAIN = "refs/heads/main"
# make release-merge's push of a release PR's merge commit, ahead of main's.
STAGED = "refs/heads/release-merge/36"
# The ci.yml runs whose accepted job records: a pull request's, a dispatch's
# and a staged release merge's push, each with its github.ref.
RECORDING_RUNS = (("pull_request", "refs/pull/36/merge"), ("workflow_dispatch", "refs/heads/feature"), ("push", STAGED))

# The gates that run after a failed or skipped upstream job, by design.
STATUS_GATES = {
    ("ci.yml", "accepted"),
    ("release-please.yml", "release-sums"),
}


def context(event, results, outputs=None, actor=OWNER, payload=None, ref=None):
    outputs = outputs or {}
    return {
        "github": {"actor_id": actor, "event_name": event, "event": payload or {}, "repository": REPOSITORY, "ref": ref},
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
        # Nor does any step's, in a workflow or a composite action.
        job_gates = {gate(WORKFLOWS[file], name) for file, name in STATUS_GATES}
        for file, text in {**WORKFLOWS, **ACTIONS}.items():
            calling = [condition for condition in conditions(text) if condition not in job_gates and calls_status(parse(condition))]
            with self.subTest(file=file):
                self.assertEqual(calling, [])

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
    def push(self, outcomes=None, cancelled=False):
        return simulate(RELEASE, "push", outcomes, cancelled)

    def test_a_push_job_runs_on_the_owners_pushes_alone(self):
        for name in jobs(RELEASE):
            with self.subTest(job=name):
                self.assertTrue(runs(RELEASE, name, "push", {}))
                self.assertFalse(runs(RELEASE, name, "push", {}, actor="1"))

    def test_release_sums_runs_after_release_please_whatever_its_result(self):
        for outcome in ("success", "failure"):
            with self.subTest(outcome=outcome):
                self.assertEqual(self.push({"release-please": outcome})["release-sums"], "success")
        self.assertEqual(self.push(cancelled=True)["release-sums"], "skipped")

    def test_every_push_runs_ci_after_its_tags_and_go_work_sum(self):
        self.assertEqual(self.push()["ci"], "success")
        for name, result in itertools.product(("release-please", "release-sums"), ("failure", "cancelled")):
            with self.subTest(upstream=name, result=result):
                self.assertFalse(runs(RELEASE, "ci", "push", {name: result}))
        self.assertFalse(runs(RELEASE, "ci", "push", {}, cancelled=True))


class CancelledJob(unittest.TestCase):
    """A job that a newer run replaces in its concurrency group ends
    cancelled while cancelled() stays false in the rest of its run, whether
    the group is the job's or a workflow it calls (the second probe,
    2026-11-28: runs 46199840458 and 46199840477). A gate that calls always()
    or !cancelled() then runs unless it reads that job's result, so each gate
    is held to what it does after any job of its run ends so."""

    # For each job ending cancelled, the jobs a push's run then skips.
    SKIPPED = {
        "release-please": {"ci"},
        # The release commits' go.work.sum was not checked.
        "release-sums": {"ci"},
        "ci": set(),
    }

    def test_each_release_gate_reads_the_result_of_a_cancelled_job_it_depends_on(self):
        self.assertEqual(set(self.SKIPPED), set(jobs(RELEASE)))
        for name, skipped in self.SKIPPED.items():
            with self.subTest(cancelled=name):
                run = simulate(RELEASE, "push", {name: "cancelled"})
                self.assertEqual({job for job, result in run.items() if result == "skipped"}, skipped)

    def test_acceptance_records_no_ci_run_any_job_of_which_ended_cancelled(self):
        # ci.yml's jobs share its workflow-level group, which replaces or
        # cancels a run whole; any of them can still end cancelled alone.
        every = {"scope": {"jobs": json.dumps(jobs(CI))}}
        owners = {"pull_request": {"user": {"id": int(OWNER)}, "head": {"repo": {"full_name": REPOSITORY}}}}
        # Only the nightly workflow requests vulnerability scans.
        idle = {"vulncheck"}
        for event, ref in RECORDING_RUNS:
            ran = simulate(CI, event, outputs=every, payload=owners, ref=ref)
            self.assertEqual({job for job, result in ran.items() if result == "skipped"}, idle, event)
            for name in set(jobs(CI)) - idle - {"accepted"}:
                with self.subTest(event=event, cancelled=name):
                    run = simulate(CI, event, {name: "cancelled"}, outputs=every, payload=owners, ref=ref)
                    skipped = {job for job, result in run.items() if result == "skipped"} - idle
                    if name == "scope":
                        self.assertEqual(skipped, set(jobs(CI)) - idle - {"scope"})
                    else:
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
        for event, ref in RECORDING_RUNS:
            with self.subTest(event=event):
                self.assertTrue(runs(CI, "accepted", event, {}, ref=ref))
                # A job the scope did not select is skipped, and that is a pass.
                self.assertTrue(runs(CI, "accepted", event, {name: "skipped" for name in others}, ref=ref))
                for name, result in itertools.product(others, ("failure", "cancelled")):
                    self.assertFalse(runs(CI, "accepted", event, {name: result}, ref=ref), (name, result))
                for result in ("failure", "cancelled", "skipped"):
                    self.assertFalse(runs(CI, "accepted", event, {"scope": result}, ref=ref), result)
                self.assertFalse(runs(CI, "accepted", event, {}, cancelled=True, ref=ref))
        # The push to main reuses a recorded run; it records nothing itself.
        self.assertFalse(runs(CI, "accepted", "push", {}, ref=MAIN))

    def test_the_owners_staged_release_merge_runs_every_job(self):
        every = {"scope": {"jobs": json.dumps(jobs(CI))}}
        run = simulate(CI, "push", outputs=every, ref=STAGED)
        self.assertEqual({job for job, result in run.items() if result != "skipped"}, set(jobs(CI)) - {"vulncheck"})
        # The Actions policy refuses another actor's push before any job runs;
        # past it, every job's gate would.
        refused = simulate(CI, "push", outputs=every, actor="1", ref=STAGED)
        self.assertEqual({job for job, result in refused.items() if result != "skipped"}, set())


if __name__ == "__main__":
    unittest.main()
