"""The expression evaluator the workflow tests decide job gates with, held to
the semantics GitHub documents for Actions expressions."""
import unittest

from ci_expressions import ExpressionError, evaluate, job_runs

CONTEXT = {
    "github": {"event_name": "push", "actor_id": "4212452", "event": {"head_commit": {"message": "chore: release main (#9)"}}},
    "needs": {
        "scope": {"result": "success", "outputs": {"jobs": '["test","lint"]', "lint": "true"}},
        "release-please": {"result": "failure", "outputs": {"parse_tag": ""}},
    },
    "inputs": {"release": False},
}


class Expressions(unittest.TestCase):
    def test_values(self):
        cases = [
            ("true", True),
            ("null", None),
            ("'it''s'", "it's"),
            ("0x10", 16.0),
            ("-1.5e1", -15.0),
            ("github.event_name", "push"),
            ("GITHUB.EVENT_NAME", "push"),
            ("github['event_name']", "push"),
            ("github.event.head_commit.message", "chore: release main (#9)"),
            ("github.missing.deeper", None),
            ("needs.release-please.outputs.parse_tag", ""),
            ("needs.*.result", ["success", "failure"]),
            ("fromJSON(needs.scope.outputs.jobs)[1]", "lint"),
            ("format('{0}-{1}{{x}}', 'a', 1)", "a-1{x}"),
            ("${{ github.actor_id }}", "4212452"),
        ]
        for text, want in cases:
            with self.subTest(text=text):
                self.assertEqual(evaluate(text, CONTEXT), want)

    def test_and_or_yield_an_operand(self):
        cases = [
            ("'' || 'b'", "b"),
            ("'a' || 'b'", "a"),
            ("'a' && 'b'", "b"),
            ("0 && 'b'", 0.0),
            ("inputs.release && 'x' || ''", ""),
            ("!inputs.release && 'x' || ''", "x"),
            ("!''", True),
            ("!'false'", False),
        ]
        for text, want in cases:
            with self.subTest(text=text):
                self.assertEqual(evaluate(text, CONTEXT), want)

    def test_precedence(self):
        cases = [
            ("true || false && false", True),
            ("(true || false) && false", False),
            ("!true == false", True),
            ("1 < 2 == true", True),
            ("github.event_name == 'push' && github.actor_id == '4212452' || false", True),
        ]
        for text, want in cases:
            with self.subTest(text=text):
                self.assertEqual(evaluate(text, CONTEXT), want)

    def test_comparison_coerces_and_ignores_case(self):
        cases = [
            ("'PUSH' == github.event_name", True),
            ("github.actor_id == 4212452", True),
            ("'' == 0", True),
            ("null == 0", True),
            ("true == 1", True),
            ("'abc' == 0", False),
            ("'abc' != 0", True),
            ("'b' > 'A'", True),
            ("'x' < 1", False),
            ("needs.scope == needs.scope", True),
            ("needs.scope == needs.release-please", False),
        ]
        for text, want in cases:
            with self.subTest(text=text):
                self.assertEqual(evaluate(text, CONTEXT), want)

    def test_functions(self):
        cases = [
            ("startsWith(github.event.head_commit.message, 'CHORE: release main')", True),
            ("endsWith(github.event.head_commit.message, '(#9)')", True),
            ("contains(needs.scope.outputs.jobs, '\"test\"')", True),
            ("contains(needs.scope.outputs.jobs, '\"tes\"')", False),
            ("contains(needs.*.result, 'FAILURE')", True),
            ("contains(needs.*.result, 'cancelled')", False),
            ("contains('abc', 'B')", True),
        ]
        for text, want in cases:
            with self.subTest(text=text):
                self.assertEqual(evaluate(text, CONTEXT), want)

    def test_refused(self):
        for text in ["a ==", "(true", "true false", "f(", "a.'b'", "hashFiles('x')", "success(1)", "a = b"]:
            with self.subTest(text=text), self.assertRaises(ExpressionError):
                evaluate(text, CONTEXT)

    def test_nan_is_unordered(self):
        self.assertFalse(evaluate("'abc' < 1", CONTEXT))
        self.assertFalse(evaluate("'abc' >= 1", CONTEXT))
        self.assertFalse(evaluate("'abc' == 'abc' && 'abc' < 'abc'", CONTEXT))

    def test_a_gate_without_a_status_function_needs_every_upstream_success(self):
        ok = {"a": "success", "b": "success"}
        cases = [
            (None, ok, False, True),
            (None, {"a": "success", "b": "skipped"}, False, False),
            ("github.event_name == 'push'", ok, False, True),
            ("github.event_name == 'push'", {"a": "failure"}, False, False),
            # A status function anywhere turns off the implicit success().
            ("!cancelled() && github.event_name == 'push'", {"a": "failure"}, False, True),
            ("!cancelled() && github.event_name == 'push'", {"a": "failure"}, True, False),
            ("failure()", {"a": "success", "b": "failure"}, False, True),
            ("failure()", ok, False, False),
            ("always()", {"a": "cancelled"}, True, True),
            ("success() || github.event_name == 'pull_request'", {"a": "skipped"}, False, False),
            # Inside a function's arguments too.
            ("contains('false', success())", {"a": "failure"}, False, True),
        ]
        for gate, results, cancelled, want in cases:
            with self.subTest(gate=gate, results=results, cancelled=cancelled):
                self.assertEqual(job_runs(gate, CONTEXT, results, cancelled), want)


if __name__ == "__main__":
    unittest.main()
