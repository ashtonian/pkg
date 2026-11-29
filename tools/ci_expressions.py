"""GitHub Actions expressions, evaluated as Actions evaluates a job's `if`, for
the workflow tests: literals, property and index access, the `*` object
filter, the operators, and the functions the workflows call. Semantics follow
https://docs.github.com/actions/reference/workflows-and-actions/expressions:
`&&` and `||` yield an operand, `==` and the comparisons coerce operands of
different types to numbers, and strings compare and match ignoring case."""
import json
import math
import re

STATUS_FUNCTIONS = ("success", "failure", "cancelled", "always")

TOKEN = re.compile(r"""
    \s*(?:
      (?P<string>'(?:[^']|'')*')
    | (?P<number>-?(?:0x[0-9a-fA-F]+|\d+(?:\.\d+)?(?:[eE][+-]?\d+)?))
    | (?P<op>&&|\|\||==|!=|<=|>=|[<>!()\[\].,*])
    | (?P<name>[A-Za-z_][A-Za-z0-9_-]*)
    )""", re.X)


class ExpressionError(ValueError):
    pass


def tokens(text):
    out, at = [], 0
    text = text.rstrip()
    while at < len(text):
        match = TOKEN.match(text, at)
        if match is None or match.end() == at:
            raise ExpressionError(f"unexpected {text[at:]!r} in {text!r}")
        at = match.end()
        kind = match.lastgroup
        out.append((kind, match[kind]))
    return out


class Parser:
    """Recursive descent over the grammar's precedence levels: || < && <
    equality < comparison < ! < property, index and call."""

    def __init__(self, text):
        self.text = text
        self.tokens = tokens(text)
        self.at = 0

    def parse(self):
        node = self.disjunction()
        if self.at != len(self.tokens):
            raise ExpressionError(f"unexpected {self.tokens[self.at][1]!r} in {self.text!r}")
        return node

    def peek(self):
        return self.tokens[self.at] if self.at < len(self.tokens) else (None, None)

    def take(self, *ops):
        kind, value = self.peek()
        if kind == "op" and value in ops:
            self.at += 1
            return value
        return None

    def expect(self, op):
        if self.take(op) is None:
            raise ExpressionError(f"expected {op!r} in {self.text!r}")

    def binary(self, operand, *ops):
        node = operand()
        while (op := self.take(*ops)) is not None:
            node = ("binary", op, node, operand())
        return node

    def disjunction(self):
        return self.binary(self.conjunction, "||")

    def conjunction(self):
        return self.binary(self.equality, "&&")

    def equality(self):
        return self.binary(self.comparison, "==", "!=")

    def comparison(self):
        return self.binary(self.negation, "<", "<=", ">", ">=")

    def negation(self):
        if self.take("!") is not None:
            return ("not", self.negation())
        return self.postfix()

    def postfix(self):
        node = self.primary()
        while True:
            if self.take(".") is not None:
                if self.take("*") is not None:
                    node = ("filter", node)
                    continue
                kind, value = self.peek()
                if kind != "name":
                    raise ExpressionError(f"expected a property name in {self.text!r}")
                self.at += 1
                node = ("property", node, ("literal", value))
            elif self.take("[") is not None:
                if self.take("*") is not None:
                    node = ("filter", node)
                else:
                    node = ("property", node, self.disjunction())
                self.expect("]")
            else:
                return node

    def primary(self):
        kind, value = self.peek()
        if kind is None:
            raise ExpressionError(f"unexpected end of {self.text!r}")
        self.at += 1
        if kind == "string":
            return ("literal", value[1:-1].replace("''", "'"))
        if kind == "number":
            return ("literal", float(int(value, 16)) if value.lower().lstrip("-").startswith("0x") else float(value))
        if kind == "op" and value == "(":
            node = self.disjunction()
            self.expect(")")
            return node
        if kind == "name":
            keyword = {"true": True, "false": False, "null": None}
            if value in keyword:
                return ("literal", keyword[value])
            if self.take("(") is not None:
                args = []
                if self.take(")") is None:
                    args.append(self.disjunction())
                    while self.take(",") is not None:
                        args.append(self.disjunction())
                    self.expect(")")
                return ("call", value.lower(), args)
            return ("context", value)
        raise ExpressionError(f"unexpected {value!r} in {self.text!r}")


class Filtered(list):
    """An array the * filter made: a property of it is that property of each
    element."""


def kind(value):
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "boolean"
    if isinstance(value, (int, float)):
        return "number"
    if isinstance(value, str):
        return "string"
    return "object"


def truthy(value):
    if kind(value) == "number":
        return value != 0 and not math.isnan(value)
    return value not in (None, False, "")


def number(value):
    k = kind(value)
    if k == "null":
        return 0.0
    if k == "boolean":
        return 1.0 if value else 0.0
    if k == "number":
        return float(value)
    if k == "string":
        text = value.strip()
        if text == "":
            return 0.0
        try:
            return float(int(text, 16)) if text.lower().startswith("0x") else float(text)
        except ValueError:
            return math.nan
    return math.nan


def string(value):
    k = kind(value)
    if k == "null":
        return ""
    if k == "boolean":
        return "true" if value else "false"
    if k == "number":
        return str(int(value)) if float(value).is_integer() else repr(float(value))
    if k == "string":
        return value
    return json.dumps(value)


def compare(a, b):
    """-1, 0 or 1, or None when the operands are unordered (NaN, objects)."""
    ka, kb = kind(a), kind(b)
    if ka == kb == "string":
        x, y = a.lower(), b.lower()
    elif ka == kb == "object":
        return 0 if a is b else None
    else:
        x, y = number(a), number(b)
        if math.isnan(x) or math.isnan(y):
            return None
    return (x > y) - (x < y)


def lookup(value, key):
    if isinstance(value, Filtered):
        return Filtered(item for item in (lookup(element, key) for element in value) if item is not None)
    if isinstance(value, dict):
        key = string(key).lower()
        for name, item in value.items():
            if name.lower() == key:
                return item
        return None
    if isinstance(value, list) and kind(key) == "number" and float(key).is_integer() and 0 <= key < len(value):
        return value[int(key)]
    return None


class Evaluator:
    def __init__(self, context, status):
        self.context = context
        self.status = status

    def eval(self, node):
        op = node[0]
        if op == "literal":
            return node[1]
        if op == "context":
            return lookup(self.context, node[1])
        if op == "property":
            return lookup(self.eval(node[1]), self.eval(node[2]))
        if op == "filter":
            value = self.eval(node[1])
            if isinstance(value, dict):
                return Filtered(value.values())
            if isinstance(value, list):
                return Filtered(value)
            return Filtered()
        if op == "not":
            return not truthy(self.eval(node[1]))
        if op == "binary":
            _, operator, left, right = node
            if operator == "&&":
                value = self.eval(left)
                return self.eval(right) if truthy(value) else value
            if operator == "||":
                value = self.eval(left)
                return value if truthy(value) else self.eval(right)
            order = compare(self.eval(left), self.eval(right))
            if operator == "==":
                return order == 0
            if operator == "!=":
                return order != 0
            if order is None:
                return False
            return {"<": order < 0, "<=": order <= 0, ">": order > 0, ">=": order >= 0}[operator]
        if op == "call":
            return self.call(node[1], [self.eval(arg) for arg in node[2]])
        raise AssertionError(node)

    def call(self, name, args):
        if name in STATUS_FUNCTIONS:
            if args:
                raise ExpressionError(f"{name}() takes no arguments")
            return True if name == "always" else self.status[name]
        if name == "contains":
            search, item = args
            if isinstance(search, list):
                return any(compare(element, item) == 0 for element in search)
            return string(item).lower() in string(search).lower()
        if name == "startswith":
            return string(args[0]).lower().startswith(string(args[1]).lower())
        if name == "endswith":
            return string(args[0]).lower().endswith(string(args[1]).lower())
        if name == "tojson":
            return json.dumps(args[0], indent=2)
        if name == "fromjson":
            return json.loads(string(args[0]))
        if name == "format":
            values = [string(value) for value in args[1:]]
            return re.sub(r"\{\{|\}\}|\{(\d+)\}", lambda m: values[int(m[1])] if m[1] else m[0][0], string(args[0]))
        raise ExpressionError(f"unsupported function {name}()")


def parse(text):
    """The syntax tree of an expression, given as written in an if: with or
    without ${{ }}."""
    text = text.strip()
    if text.startswith("${{") and text.endswith("}}"):
        text = text[3:-2]
    return Parser(text).parse()


def calls_status(node):
    """Whether the expression calls a status function anywhere, which turns
    off the success() Actions otherwise puts in front of it."""
    if isinstance(node, list):
        return any(calls_status(child) for child in node)
    if not isinstance(node, tuple):
        return False
    if node[0] == "call" and node[1] in STATUS_FUNCTIONS:
        return True
    return any(calls_status(child) for child in node[1:])


def evaluate(text, context, status=None):
    """The value of an expression."""
    status = status or {"success": True, "failure": False, "cancelled": False}
    return Evaluator(context, status).eval(parse(text))


def job_runs(gate, context, results, cancelled=False):
    """Whether a job with the gate (its if, or None) runs, given the results
    of the jobs it needs, directly or through them (results: job name to
    success, failure, cancelled or skipped). Without a status function the
    gate runs only after every one of them succeeded."""
    status = {
        "success": all(result == "success" for result in results.values()) and not cancelled,
        "failure": any(result == "failure" for result in results.values()),
        "cancelled": cancelled,
    }
    if gate is None:
        return status["success"]
    tree = parse(gate)
    if not calls_status(tree):
        return status["success"] and truthy(Evaluator(context, status).eval(tree))
    return truthy(Evaluator(context, status).eval(tree))
