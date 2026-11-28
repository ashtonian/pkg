"""Job gates, evaluated as Actions evaluates them (ci_expressions.py). A gate
without a status function runs only after every job it needs succeeded. One
that calls always(), cancelled(), failure() or success() can run after a job
it needs failed or was skipped, so each such gate is listed here with the
upstream results it runs after, and no other condition calls one."""
from pathlib import Path
import itertools
import unittest

from ci_expressions import calls_status, job_runs, parse
from ci_workflows import conditions, gate, jobs, needs, upstream

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = {path.name: path.read_text() for path in sorted((ROOT / ".github/workflows").glob("*.yml"))}
ACTIONS = {str(path.relative_to(ROOT)): path.read_text() for path in sorted((ROOT / ".github/actions").glob("*/action.yml"))}
CI = WORKFLOWS["ci.yml"]
RELEASE = WORKFLOWS["release-please.yml"]
OWNER = "4212452"

# The gates that run after a failed or skipped upstream job, by design.
STATUS_GATES = {
    ("ci.yml", "accepted"),
    ("release-please.yml", "release-sums"),
    ("release-please.yml", "publish"),
}


def context(event, results, outputs=None):
    outputs = outputs or {}
    return {
        "github": {"actor_id": OWNER, "event_name": event},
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
            for condition in conditions(text):
                with self.subTest(file=file, condition=condition):
                    self.assertTrue(condition in job_gates or not calls_status(parse(condition)))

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
    TAGGED = {"sdk-release": {"tag": "parse/v1.2.3", "refusals": ""}}

    def push(self, outcomes=None, outputs=TAGGED, cancelled=False):
        return simulate(RELEASE, "push", outcomes, cancelled, outputs=outputs)

    def test_release_sums_runs_after_release_please_whatever_its_result(self):
        for outcome in ("success", "failure"):
            with self.subTest(outcome=outcome):
                self.assertEqual(self.push({"release-please": outcome})["release-sums"], "success")
        self.assertEqual(self.push(cancelled=True)["release-sums"], "skipped")
        self.assertEqual(simulate(RELEASE, "workflow_dispatch")["release-sums"], "skipped")

    def test_every_push_runs_ci_after_its_tags_go_work_sum_and_selection(self):
        self.assertEqual(self.push()["ci"], "success")
        self.assertEqual(self.push(outputs={})["ci"], "success")
        for job in ("release-please", "release-sums", "sdk-release"):
            with self.subTest(failed=job):
                self.assertEqual(self.push({job: "failure"})["ci"], "skipped")

    def test_a_push_publishes_only_after_its_selection_and_its_ci_passed(self):
        self.assertEqual(self.push()["publish"], "success")
        self.assertEqual(self.push(outputs={"sdk-release": {"tag": ""}})["publish"], "skipped")
        for job in ("release-please", "release-sums", "sdk-release", "ci"):
            with self.subTest(failed=job):
                self.assertEqual(self.push({job: "failure"})["publish"], "skipped")
        self.assertEqual(self.push(cancelled=True)["publish"], "skipped")

    def test_a_release_no_run_publishes_fails_the_push_beside_the_heads_publication(self):
        refused = {"sdk-release": {"tag": "parse/v1.2.4", "refusals": "parse/v1.2.3 is not published: …"}}
        run = self.push(outputs=refused)
        self.assertEqual((run["unpublished"], run["publish"]), ("success", "success"))
        self.assertEqual(self.push()["unpublished"], "skipped")
        self.assertEqual(self.push({"sdk-release": "failure"}, outputs=refused)["unpublished"], "skipped")

    def test_a_dispatch_publishes_a_released_tag_without_the_push_jobs(self):
        run = simulate(RELEASE, "workflow_dispatch")
        self.assertEqual([run[job] for job in ("release-please", "release-sums", "sdk-release", "ci", "release-pr", "unpublished")], ["skipped"] * 6)
        self.assertEqual(run["publish"], "success")
        self.assertEqual(simulate(RELEASE, "workflow_dispatch", cancelled=True)["publish"], "skipped")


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
