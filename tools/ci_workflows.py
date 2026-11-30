"""The parts of this repository's workflow files the workflow tests read: its
jobs, each job's text, if and needs. The files keep one job per two-space key
under jobs:, and each job's if and needs on one line."""
import re


def job(workflow, name):
    """The text of one job of a workflow."""
    return re.split(r"\n  (?=[a-z-]+:\n)", workflow.split(f"\n  {name}:\n", 1)[1], maxsplit=1)[0]


def jobs(workflow):
    return re.findall(r"^  ([a-z-]+):\n", workflow.split("\njobs:\n", 1)[1], re.M)


def gate(workflow, name):
    """A job's if, unquoted (a double-quoted one holds no escapes), or None."""
    match = re.search(r'^    if: "?(.+?)"?$', job(workflow, name), re.M)
    return None if match is None else match[1]


def needs(workflow, name):
    listed = re.search(r"^    needs: (.+)$", job(workflow, name), re.M)
    return [] if listed is None else listed[1].strip("[]").replace(" ", "").split(",")


def upstream(workflow, name):
    """Every job a job needs, directly or through the jobs it needs."""
    seen, pending = [], list(needs(workflow, name))
    while pending:
        other = pending.pop(0)
        if other not in seen:
            seen.append(other)
            pending.extend(needs(workflow, other))
    return seen


def conditions(text):
    """Every if in a workflow or composite action, a job's or a step's."""
    return re.findall(r'^ *(?:- )?if: "?(.+?)"?$', text, re.M)


def stop_steps(workflow):
    """The (job, make target) of each step that runs always() and does
    nothing but stop a database server its job started (a make target
    ending -down)."""
    found = set()
    for name in jobs(workflow):
        for target in re.findall(r"^ +if: always\(\)\n +run: make (\S+-down)$", job(workflow, name), re.M):
            found.add((name, target))
    return found
