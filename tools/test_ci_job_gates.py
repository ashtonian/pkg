"""Job gates, evaluated by GitHub's own expression evaluator (go-ci-actions'
lib/expressions.py, which make test-ci puts on the import path). A gate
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

import expressions
import workflow_jobs
import workflow_outline

ROOT = Path(__file__).resolve().parents[1]
TEXTS = {path.name: workflow_outline.read_file(path) for path in sorted((ROOT / ".github/workflows").glob("*.yml"))}
WORKFLOWS = {name: workflow_jobs.Workflow(text) for name, text in TEXTS.items()}
ACTIONS = {str(path.relative_to(ROOT)): workflow_outline.read_file(path) for path in sorted((ROOT / ".github/actions").glob("*/action.yml"))}
CI = WORKFLOWS["ci.yml"]
RELEASE = WORKFLOWS["release-please.yml"]
RELEASE_PR = WORKFLOWS["release-pr.yml"]
RELEASE_NOTES = WORKFLOWS["release-notes.yml"]
GO_NEXT = WORKFLOWS["go-next.yml"]
OWNER = "4212452"
# dependabot[bot]'s account.
DEPENDABOT = "49699333"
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
RESULTS = ("success", "failure", "cancelled", "skipped")
# GitHub's evaluator, one process for this module's tests (setUpModule).
EVALUATOR = None


def setUpModule():
    global EVALUATOR
    EVALUATOR = expressions.Evaluator()
    unittest.addModuleCleanup(EVALUATOR.close)


def context(event, results, outputs=None, actor=OWNER, payload=None, ref=None, inputs=None):
    outputs = outputs or {}
    return {
        "github": {"actor_id": actor, "event_name": event, "event": payload or {}, "repository": REPOSITORY, "ref": ref},
        "needs": {name: {"result": result, "outputs": outputs.get(name, {})} for name, result in results.items()},
        "inputs": inputs or {},
        "vars": {},
    }


def opened_by(author, repository=REPOSITORY):
    """A pull_request event's payload: who opened it, and the repository its branch is in."""
    return {"pull_request": {"user": {"id": int(author)}, "head": {"repo": {"full_name": repository}}}}


def simulate(workflow, event, outcomes=None, cancelled=False, **kwargs):
    """Each job's result in a run of the workflow, in the order the jobs
    need each other: a job that runs ends with its outcome (success unless
    outcomes says otherwise), and one whose gate is false is skipped."""
    results, pending = {}, list(workflow.jobs())
    while pending:
        name = next(name for name in pending if all(other in results for other in workflow.needs(name)))
        pending.remove(name)
        ancestors = {other: results[other] for other in workflow.upstream(name)}
        direct = {other: results[other] for other in workflow.needs(name)}
        ran = EVALUATOR.job_runs(workflow.gate(name), context(event, direct, **kwargs), ancestors, cancelled)
        results[name] = (outcomes or {}).get(name, "success") if ran else "skipped"
    return results


def runs(workflow, name, event, results, cancelled=False, **kwargs):
    """Whether the job runs, given each upstream job's result (missing:
    success) and the event."""
    ancestors = {other: results.get(other, "success") for other in workflow.upstream(name)}
    direct = {other: ancestors[other] for other in workflow.needs(name)}
    return EVALUATOR.job_runs(workflow.gate(name), context(event, direct, **kwargs), ancestors, cancelled)


class StatusFunctions(unittest.TestCase):
    def test_only_the_listed_gates_call_a_status_function(self):
        calling = {
            (file, name)
            for file, workflow in WORKFLOWS.items()
            for name in workflow.jobs()
            if workflow.gate(name) is not None and EVALUATOR.calls_status(workflow.gate(name))
        }
        self.assertEqual(calling, STATUS_GATES)
        # Nor does any step's, in a workflow or a composite action.
        job_gates = {WORKFLOWS[file].gate(name) for file, name in STATUS_GATES}
        for file, text in {**TEXTS, **ACTIONS}.items():
            calling = [condition for condition in workflow_jobs.conditions(text) if condition not in job_gates and EVALUATOR.calls_status(condition)]
            with self.subTest(file=file):
                self.assertEqual(calling, [])

    def test_every_other_job_needs_every_upstream_success(self):
        for file, workflow in WORKFLOWS.items():
            for name in workflow.jobs():
                if (file, name) in STATUS_GATES or not workflow.upstream(name):
                    continue
                for other, result in itertools.product(workflow.upstream(name), ("failure", "cancelled", "skipped")):
                    with self.subTest(file=file, job=name, upstream=other, result=result):
                        for event in ("push", "pull_request", "workflow_dispatch"):
                            self.assertFalse(runs(workflow, name, event, {other: result}))


class Admission(unittest.TestCase):
    """Who a pull request's or a staged release merge's run takes a
    self-hosted runner for. The Actions policy starts no run for any actor
    but the owner; past it, ci.yml's scope job is the gate every other job
    needs, and release-notes.yml repeats it."""
    # Every job, selected: a job the gate refuses must be skipped through the
    # scope it needs, not for want of a selection.
    EVERY = {"scope": {"jobs": json.dumps(CI.jobs())}}
    # Only the nightly runs it.
    NIGHTLY = {"vulncheck"}
    ADMITTED = {
        "the owner's push to their own pull request": (OWNER, opened_by(OWNER)),
        "the owner's push to a Dependabot pull request": (OWNER, opened_by(DEPENDABOT)),
    }
    REFUSED = {
        "Dependabot's push to its own pull request": (DEPENDABOT, opened_by(DEPENDABOT)),
        "the owner's push to another author's pull request": (OWNER, opened_by("1")),
        "the owner's push to their pull request from a fork": (OWNER, opened_by(OWNER, "someone/pkg")),
        "the owner's push to a Dependabot pull request from a fork": (OWNER, opened_by(DEPENDABOT, "someone/pkg")),
        "another actor's push to their own pull request": ("1", opened_by("1")),
    }

    def ran(self, actor, payload):
        run = simulate(CI, "pull_request", outputs=self.EVERY, actor=actor, payload=payload)
        return {job for job, result in run.items() if result != "skipped"}

    def test_an_admitted_pull_request_runs_every_job(self):
        for case, (actor, payload) in self.ADMITTED.items():
            with self.subTest(case):
                self.assertEqual(self.ran(actor, payload), set(CI.jobs()) - self.NIGHTLY)
                self.assertTrue(runs(RELEASE_NOTES, "commits", "pull_request", {}, actor=actor, payload=payload))

    def test_any_other_pull_request_runs_only_the_refusal(self):
        # accepted then takes a runner of GitHub's and fails the required check
        # (AcceptanceGate).
        for case, (actor, payload) in self.REFUSED.items():
            with self.subTest(case):
                self.assertEqual(self.ran(actor, payload), {"accepted"})
                self.assertFalse(runs(RELEASE_NOTES, "commits", "pull_request", {}, actor=actor, payload=payload))

    def test_the_owners_staged_release_merge_runs_every_job(self):
        run = simulate(CI, "push", outputs=self.EVERY, ref=STAGED)
        self.assertEqual({job for job, result in run.items() if result != "skipped"}, set(CI.jobs()) - self.NIGHTLY)
        # The Actions policy refuses another actor's push before any job runs;
        # past it, only the refusal would.
        refused = simulate(CI, "push", outputs=self.EVERY, actor="1", ref=STAGED)
        self.assertEqual({job for job, result in refused.items() if result != "skipped"}, {"accepted"})

    def test_both_workflows_admit_the_same_runs(self):
        self.assertEqual(RELEASE_NOTES.gate("commits"), CI.gate("scope"))


class NamedGo(unittest.TestCase):
    """A run on a Go release its caller names (inputs.go-version): a dispatch
    of ci.yml that names one, or a workflow that calls ci.yml with one."""
    CANDIDATE = {"go-version": "go1.28rc1"}
    EVERY = {"scope": {"jobs": json.dumps(CI.jobs())}}
    # lint's pinned Go and httpx's floor are those jobs' subjects, and
    # accepted records only the runs a merge may reuse.
    LEFT_OUT = {"lint", "minimum-go", "accepted"}
    # The jobs whose Go is theirs whatever the caller names: the scope reads
    # the package graph and builds nothing.
    OWN = {"scope": "'1.27.x'", "lint": "'1.27.0'", "minimum-go": "'1.26.x'"}

    @staticmethod
    def go_versions(name):
        """The go-version of each Go setup in a ci.yml job."""
        return re.findall(r"^          go-version: (.+)$", CI.text(name), re.M)

    def test_it_runs_every_job_whose_go_is_not_its_subject_and_records_nothing(self):
        for event in ("schedule", "workflow_dispatch"):
            with self.subTest(event=event):
                run = simulate(CI, event, outputs=self.EVERY, inputs=self.CANDIDATE, ref=MAIN)
                ran = {name for name, result in run.items() if result != "skipped"}
                self.assertEqual(ran, set(CI.jobs()) - Admission.NIGHTLY - self.LEFT_OUT)
        # Without the input the same dispatch runs and records them all.
        run = simulate(CI, "workflow_dispatch", outputs=self.EVERY, ref=MAIN)
        self.assertEqual({name for name, result in run.items() if result != "skipped"}, set(CI.jobs()) - Admission.NIGHTLY)

    def test_each_job_sets_up_the_callers_go_in_place_of_its_own(self):
        for name in CI.jobs():
            versions = self.go_versions(name)
            with self.subTest(job=name):
                if name in self.OWN:
                    self.assertEqual(versions, [self.OWN[name]])
                    continue
                if name in self.LEFT_OUT:
                    self.assertEqual(versions, [])
                    continue
                self.assertEqual(len(versions), 1)
                own = EVALUATOR.evaluate(versions[0], context("pull_request", {}))
                self.assertIn(own, ("1.27.x", "stable"))
                self.assertEqual(EVALUATOR.evaluate(versions[0], context("schedule", {}, inputs=self.CANDIDATE)), "go1.28rc1")

    def test_both_callers_can_name_the_release(self):
        # A dispatch's inputs and a call's are read alike, as inputs.go-version.
        ci_text = TEXTS["ci.yml"]
        dispatched = ci_text.split("\n  workflow_dispatch:\n", 1)[1].split("\n  push:\n", 1)[0]
        called = ci_text.split("\n  workflow_call:\n", 1)[1].split("\n    secrets:\n", 1)[0]
        for inputs in (dispatched, called):
            declared = inputs.split("\n      go-version:\n", 1)[1]
            self.assertRegex(declared, r"\A        description: .+\n        type: string\n        default: ''(\n|\Z)")

    def test_the_scheduled_run_checks_the_candidate_while_there_is_one(self):
        candidate = {"candidate": {"version": self.CANDIDATE["go-version"]}}
        for event in ("schedule", "workflow_dispatch"):
            with self.subTest(event=event):
                self.assertEqual(simulate(GO_NEXT, event, outputs=candidate), {"candidate": "success", "ci": "success"})
                none = simulate(GO_NEXT, event, outputs={"candidate": {"version": ""}})
                self.assertEqual(none, {"candidate": "success", "ci": "skipped"})
                self.assertEqual(simulate(GO_NEXT, event, outputs=candidate, actor="1"), {"candidate": "skipped", "ci": "skipped"})
        self.assertIn("      version: ${{ steps.newest.outputs.version }}\n", GO_NEXT.text("candidate"))
        self.assertIn("      - id: newest\n        uses: ashtonian/go-ci-actions/next-go@", GO_NEXT.text("candidate"))
        called = GO_NEXT.text("ci")
        self.assertIn("    uses: ./.github/workflows/ci.yml\n", called)
        self.assertIn("      go-version: ${{ needs.candidate.outputs.version }}\n", called)


class ReleaseGates(unittest.TestCase):
    def push(self, outcomes=None, cancelled=False):
        return simulate(RELEASE, "push", outcomes, cancelled)

    def test_a_push_job_runs_on_the_owners_pushes_alone(self):
        for name in RELEASE.jobs():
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
        self.assertEqual(set(self.SKIPPED), set(RELEASE.jobs()))
        for name, skipped in self.SKIPPED.items():
            with self.subTest(cancelled=name):
                run = simulate(RELEASE, "push", {name: "cancelled"})
                self.assertEqual({job for job, result in run.items() if result == "skipped"}, skipped)

    def test_a_cancelled_ci_job_leaves_the_others_and_the_required_check_running(self):
        # ci.yml's jobs share its workflow-level group, which replaces or
        # cancels a run whole; any of them can still end cancelled alone.
        every = {"scope": {"jobs": json.dumps(CI.jobs())}}
        owners = opened_by(OWNER)
        # Only the nightly workflow requests vulnerability scans.
        idle = {"vulncheck"}
        for event, ref in RECORDING_RUNS:
            ran = simulate(CI, event, outputs=every, payload=owners, ref=ref)
            self.assertEqual({job for job, result in ran.items() if result == "skipped"}, idle, event)
            for name in set(CI.jobs()) - idle - {"accepted"}:
                with self.subTest(event=event, cancelled=name):
                    run = simulate(CI, event, {name: "cancelled"}, outputs=every, payload=owners, ref=ref)
                    skipped = {job for job, result in run.items() if result == "skipped"} - idle
                    if name == "scope":
                        self.assertEqual(skipped, set(CI.jobs()) - idle - {"scope", "accepted"})
                    else:
                        self.assertEqual(skipped, set())

    def test_a_replaced_release_pr_leaves_every_other_job_alone(self):
        # Its run holds it alone; release-please.yml's runs do not hold it.
        self.assertEqual((RELEASE_PR.jobs(), RELEASE_PR.needs("release-pr")), (["release-pr"], []))
        self.assertNotIn("release-pr", RELEASE.jobs())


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
    """GitHub counts a required check whose job was skipped as passed, so the
    job runs whatever the others did and its first step refuses what must not
    merge. On a staged release merge's push it is the check main requires
    of the commit that push then lands."""

    @staticmethod
    def refuses(event, ref, results):
        """Whether the job's first step, the one that fails it, runs."""
        condition = re.search(r"^      - name: .+\n        if: (.+)\n        run: \|\n(?:          .+\n)*          exit 1$", CI.text("accepted"), re.M)[1]
        return bool(EVALUATOR.evaluate(condition, context(event, {name: results.get(name, "success") for name in CI.needs("accepted")}, ref=ref)))

    def test_it_runs_on_every_pull_request_dispatch_and_staged_release_merge_whatever_the_other_jobs_did(self):
        for (event, ref), name, result, cancelled in itertools.product(RECORDING_RUNS, CI.needs("accepted"), RESULTS, (False, True)):
            with self.subTest(event=event, job=name, result=result, cancelled=cancelled):
                self.assertTrue(runs(CI, "accepted", event, {name: result}, cancelled, ref=ref))
        # A stranger's pull request, whose scope does not run, is refused, not skipped.
        self.assertTrue(runs(CI, "accepted", "pull_request", {}, actor="1"))
        # The push to main reuses a recorded run; it records nothing itself.
        self.assertFalse(runs(CI, "accepted", "push", {}, ref=MAIN))

    def test_a_run_whose_scope_was_skipped_takes_no_self_hosted_runner(self):
        runner = re.search(r"^    runs-on: (.+)$", CI.text("accepted"), re.M)[1]
        for result in RESULTS:
            with self.subTest(scope=result):
                want = "ubuntu-latest" if result == "skipped" else "arc-pkg-light"
                self.assertEqual(EVALUATOR.evaluate(runner, context("pull_request", {"scope": result})), want)

    def test_it_refuses_a_run_any_job_of_which_failed_was_cancelled_or_never_started(self):
        first = CI.text("accepted").split("    steps:\n", 1)[1]
        self.assertTrue(first.startswith("      - name: Require the change scope"))
        others = [name for name in CI.needs("accepted") if name != "scope"]
        self.assertTrue(others)
        for event, ref in RECORDING_RUNS:
            with self.subTest(event=event):
                self.assertFalse(self.refuses(event, ref, {}))
                # A job the scope did not select is skipped, and that is a pass.
                self.assertFalse(self.refuses(event, ref, {name: "skipped" for name in others}))
                for name, result in itertools.product(others, ("failure", "cancelled")):
                    self.assertTrue(self.refuses(event, ref, {name: result}), (name, result))
                for result in ("failure", "cancelled", "skipped"):
                    self.assertTrue(self.refuses(event, ref, {"scope": result}), result)

if __name__ == "__main__":
    unittest.main()
