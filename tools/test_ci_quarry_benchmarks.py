"""Quarry workload provisioning and profile output."""
import unittest

from test_ci_release_checks import ignored, job
import ci_release_checks as ci

SCRIPT = "tools/bench-quarry.sh"


class ParseBenchmarks(unittest.TestCase):
    def test_benchmark_script_needs_no_release_checks(self):
        self.assertTrue(ignored(SCRIPT))
        self.assertEqual(ci.release_checks([SCRIPT]), [])

    def test_the_job_provisions_the_workload_databases(self):
        benchmarks = job("quarry-benchmarks")
        for required in ("QUARRY_REQUIRE_PG: '1'", "QUARRY_REQUIRE_COCKROACH: '1'", "QUARRY_POSTGRES_DSN: ",
                         "make -s quarry-cockroach-up", "run: make quarry-cockroach-down"):
            self.assertIn(required, benchmarks, "the integration lane runs the workload on PostgreSQL and CockroachDB")
        self.assertRegex(benchmarks, r"(?m)^        image: postgis/postgis:[0-9.-]+@sha256:[0-9a-f]{64}$")

    def test_the_job_uploads_what_the_script_records(self):
        benchmarks = job("quarry-benchmarks")
        self.assertRegex(benchmarks, rf"(?m)^        run: {SCRIPT} quarry-benchmarks$")
        self.assertRegex(benchmarks, r"(?m)^          path: quarry-benchmarks$")


if __name__ == "__main__":
    unittest.main()
