#!/usr/bin/env python3
"""Plans and checks the consolidated Gate qualification run (26 December 2026).

A branch may hold .github/qualify.json, which names the systems and the part of the tests to run. Without it every
part runs on every system. The plan job writes the matrix for the test jobs; each test job runs its entry and is red
unless the go test run exited 0 and the named test, or at least one test, really passed. Standard library only.
"""
import argparse
import json
import os
import re
import subprocess
import sys

SYSTEMS = {"linux": "ubuntu-latest", "macos": "macos-latest", "windows": "windows-latest"}
PARTS = ("small", "e2e", "one")
PACKAGES = (".", "./internal/...", "./e2e")
PIECES = 3  # the end-to-end tests are dealt into this many pieces; each is expected under 45 minutes (unmeasured)
FIELDS = ("systems", "part", "piece", "test", "package")
GATE = os.path.join("qualification-gate", "src")
E2E = os.path.join(GATE, "e2e")
MAIN_REFS = ("refs/heads/main", "main")
TEST_NAME = re.compile(r"Test\w*")
TEST_FUNC = re.compile(r"^func (Test\w*)\(\w+ \*testing\.T\)", re.MULTILINE)


# The only tests that may skip, by system: each needs something that system does not have. Any other skip is red,
# and a new one is written here with its reason (26 December 2026).
MAY_SKIP = {"linux": (), "macos": (), "windows": (
    "TestStageTwoKeysHoldTheCompilersStageOneAsksNone",  # the stand-in compilers are shell scripts
    "TestAPinnedToolchainIsInstalledOnceAndNoStepInstallsOne",  # the stand-in rustc is a shell script
    "TestPlanningDoesNotStartAGitProcessPerCheck",  # git is counted through a shell script
    "TestAStoredOutputThatLostItsModeIsNotReused",  # Windows has no executable bit
    "TestLinksInAStoredOutputStayLinks",  # links need privileges on Windows
    # a Unix shell line; the same proof for Windows is still to be written (owner B)
    "TestJourneyRunsFromAnotherTerminal/cancelling_or_killing_a_build_ends_every_program_its_steps_started",
)}


class Refused(Exception):
    """A request or a run that ends red; the message is the sentence shown to the coder."""


def check_request(data):
    """The request as typed values, or a Refused with a sentence that says what is wrong."""
    if not isinstance(data, dict):
        raise Refused('qualify.json must be a JSON object with "systems" and "part"')
    extra = sorted(str(key) for key in data if key not in FIELDS)
    if extra:
        raise Refused("qualify.json has fields it does not know: " + ", ".join(extra))
    systems = data.get("systems")
    if not isinstance(systems, list) or not systems:
        raise Refused('"systems" must be a non-empty list of linux, windows or macos')
    for system in systems:
        if not isinstance(system, str) or system not in SYSTEMS:
            raise Refused(f"unknown system {system!r}: use linux, windows or macos")
    if len(set(systems)) != len(systems):
        raise Refused('"systems" names a system twice')
    part = data.get("part")
    if not isinstance(part, str) or part not in PARTS:
        raise Refused(f'"part" must be small, e2e or one, not {part!r}')
    piece, test, package = data.get("piece"), data.get("test"), data.get("package")
    names = test if isinstance(test, list) and test else [test]
    if test is not None and any(not isinstance(name, str) or not TEST_NAME.fullmatch(name) for name in names):
        raise Refused(f'"test" must be the exact name of a Go test, such as TestP045, or a list of them, not {test!r}')
    if package is not None and (not isinstance(package, str) or package not in PACKAGES):
        raise Refused('"package" must be ., ./internal/... or ./e2e')
    if part == "small":
        if piece is not None or package is not None:
            raise Refused('part small takes no "piece" and no "package"')
    elif part == "e2e":
        if type(piece) is not int or not 1 <= piece <= PIECES:
            raise Refused(f'part e2e needs "piece", a number from 1 to {PIECES}')
        if test is not None or package is not None:
            raise Refused('part e2e runs whole pieces: for one test use part one with its "package"')
    else:
        if not test or not package:
            raise Refused('part one needs "test" (the exact name) and "package" (., ./internal/... or ./e2e)')
        if piece is not None:
            raise Refused('part one takes no "piece"')
    return {"systems": systems, "part": part, "piece": piece, "test": test, "package": package}


def read_request(root, ref):
    """The request the commit holds, or None when it holds no .github/qualify.json."""
    path = os.path.join(root, ".github", "qualify.json")
    if not os.path.exists(path):
        return None
    if ref in MAIN_REFS:
        raise Refused("qualify.json is refused on main: a branch carries it, and it is taken out when merging")
    try:
        with open(path, encoding="utf-8") as stream:
            data = json.load(stream)
    except ValueError as error:
        raise Refused(f"qualify.json is not valid JSON: {error}")
    return check_request(data)


def list_tests(root):
    """Every test function of the end-to-end package, read from its files at run time."""
    folder = os.path.join(root, E2E)
    names = set()
    for name in sorted(os.listdir(folder)):
        if name.endswith("_test.go"):
            with open(os.path.join(folder, name), encoding="utf-8") as stream:
                names.update(TEST_FUNC.findall(stream.read()))
    if not names:
        raise Refused("no test functions were found in " + E2E)
    return sorted(names)


def split(tests, pieces=PIECES):
    """The pieces: every test in exactly one piece, dealt out in name order."""
    ordered = sorted(tests)
    out = [ordered[index::pieces] for index in range(pieces)]
    if any(not piece for piece in out):
        raise Refused(f"the end-to-end tests ({len(ordered)}) do not fill {pieces} pieces")
    return out


def jobs_for(request):
    """The jobs of each system: a part with its piece, test or package."""
    if request is None:
        return [{"part": "small", "piece": None, "test": None, "package": None}] + [
            {"part": "e2e", "piece": number, "test": None, "package": None} for number in range(1, PIECES + 1)]
    return [{key: request[key] for key in ("part", "piece", "test", "package")}]


def names_of(test):
    return [] if test is None else test if isinstance(test, list) else [test]


def label(job):
    names = names_of(job["test"])
    shown = names[0] + (f" and {len(names) - 1} more" if len(names) > 1 else "") if names else ""
    if job["part"] == "small":
        return ("small " + shown).strip()
    if job["part"] == "e2e":
        return f"e2e {job['piece']} of {PIECES}"
    return shown


def matrix_for(request):
    systems = request["systems"] if request else list(SYSTEMS)
    include = []
    for system in systems:
        for job in jobs_for(request):
            include.append({"name": label(job), "system": system, "os": SYSTEMS[system], **job})
    return {"include": include}


def command(request, tests):
    """What a job runs: whether it vets, its packages, the -run pattern and the test that must pass."""
    part, must = request["part"], names_of(request["test"])
    pattern = "^(" + "|".join(must) + ")$" if must else None
    if part == "small":
        return True, [".", "./internal/..."], pattern, must
    if part == "e2e":
        names = split(tests)[request["piece"] - 1]
        return False, ["./e2e"], "^(" + "|".join(names) + ")$", []
    return False, [request["package"]], pattern, must


def write_outputs(values):
    text = "".join(f"{key}={value}\n" for key, value in values.items())
    path = os.environ.get("GITHUB_OUTPUT")
    if path:
        with open(path, "a", encoding="utf-8") as stream:
            stream.write(text)
    else:
        sys.stdout.write(text)


def plan(root, ref):
    request = read_request(root, ref)
    tests = list_tests(root)
    split(tests)
    matrix = matrix_for(request)
    print("qualify: " + ("qualify.json" if request else "no qualify.json: every part on every system")
          + f", {len(matrix['include'])} jobs")
    write_outputs({"has_file": "false" if request is None else "true",
                   "matrix": json.dumps(matrix, separators=(",", ":"))})


def read_events(text):
    """Each line of go test -json as an event; a line that is not one is a problem."""
    events, problems = [], []
    for line in text.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            problems.append("an output line is not a go test event: " + line[:200])
            continue
        if isinstance(event, dict):
            events.append(event)
        else:
            problems.append("an output line is not a go test event: " + line[:200])
    return events, problems


def verdict(events, code, must, system):
    """Problems that make the run red: a failure, a non-zero exit, or no test that passed (or the named one not)."""
    problems, passed = [], set()
    for event in events:
        action, name = event.get("Action"), event.get("Test")
        if action == "fail":
            problems.append("failed: " + (name or str(event.get("Package", "?"))))
        elif action == "pass" and name:
            passed.add(name)
        elif action == "skip" and name and name not in MAY_SKIP[system]:
            problems.append(f"skipped: {name} is not among the tests that may skip on {system}")
    if code != 0:
        problems.append(f"go test exited with {code}")
    if not must and not passed:
        problems.append("no test ran and passed: zero tests is a failure")
    for name in must:
        if name not in passed:
            problems.append(f"{name} did not run and pass: a name that matches no test is a failure")
    return problems


def run(root, entry_text):
    try:
        entry = json.loads(entry_text)
    except ValueError:
        raise Refused("the run was given no matrix entry")
    if not isinstance(entry, dict):
        raise Refused("the run was given no matrix entry")
    request = check_request({"systems": [entry.get("system")], **{key: entry.get(key) for key in FIELDS[1:]}})
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")  # Windows writes cp1252 otherwise and stops at an arrow
    vet, packages, pattern, must = command(request, list_tests(root))
    gate = os.path.join(root, GATE)
    if vet and subprocess.run(["go", "vet", "./..."], cwd=gate).returncode != 0:
        raise Refused("go vet failed")
    args = ["go", "test", "-json", "-count=1", "-timeout", "20m" if request["part"] == "small" else "40m"]
    if pattern:
        args += ["-run", pattern]
    events, problems = [], []
    with subprocess.Popen(args + packages, cwd=gate, stdout=subprocess.PIPE, text=True, encoding="utf-8", errors="replace") as proc:
        for line in proc.stdout:  # shown as it comes: a job that is cut off keeps its log
            seen, wrong = read_events(line)
            events += seen
            problems += wrong
            for event in seen:
                if event.get("Output"):
                    sys.stdout.write(event["Output"])
                    sys.stdout.flush()
    problems += verdict(events, proc.returncode, must, request["systems"][0])
    if problems:
        raise Refused("the run is red: " + "; ".join(problems))
    print("qualify: the run passed" + (f", {', '.join(must)} ran and passed" if must else ""))
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description="Plan and check the consolidated Gate qualification run.")
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("plan").add_argument("--root", default=".")
    commands.add_parser("run").add_argument("--root", default=".")
    check = commands.add_parser("verdict", help="judge a saved go test -json stream, given go test's exit code (P094, 26 December 2026)")
    check.add_argument("file")
    check.add_argument("code", type=int)
    args = parser.parse_args(argv)
    try:
        if args.command == "plan":
            plan(args.root, os.environ.get("GITHUB_REF", ""))
            return 0
        if args.command == "verdict":
            events, problems = [], []
            with open(args.file, encoding="utf-8", errors="replace") as stream:
                for line in stream:
                    seen, wrong = read_events(line)
                    events += seen
                    problems += wrong
            problems += verdict(events, args.code, [], "linux")  # the race run is Linux only
            if problems:
                raise Refused("the run is red: " + "; ".join(problems))
            print("qualify: the run passed")
            return 0
        return run(args.root, os.environ.get("ENTRY", ""))
    except Refused as error:
        print("qualify: " + str(error), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
