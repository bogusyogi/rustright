#!/usr/bin/env python3
"""Plans and checks the consolidated Gate qualification run (26 December 2026).

A branch may hold .github/qualify.json, which names the systems and the part of the tests to run. Without it every
part runs on every system. The plan job writes the matrix for the test jobs; each test job runs its entry and is red
unless the go test run exited 0 and the named test, or at least one test, really passed. Standard library only.
"""
import argparse
import json
import mutate_diff
import os
import posixpath
import re
import shutil
import subprocess
import sys
import tempfile
import time

SYSTEMS = {"linux": "ubuntu-latest", "macos": "macos-latest", "windows": "windows-latest"}
PARTS = ("small", "e2e", "one", "mutate")
PACKAGES = (".", "./internal/...", "./e2e")
PIECES = 3  # the end-to-end tests are dealt into this many pieces; each is expected under 45 minutes (unmeasured)
# The mutate part (26 December 2026): the breaks of the changed Go lines are dealt into pieces, twelve by default.
MUTATE_PIECES = 12  # the default count, and qualify.json's "pieces" when it names none
MUTATE_MAX_PIECES = 40
MUTATE_BUDGET = 15 * 60  # no new break starts after this many seconds of a piece; the rest are reported not run
MUTATE_BUILD_WAIT = 5 * 60  # the build of one break's test binary
MUTATE_TARGET_LIMIT, MUTATE_TARGET_WAIT = "2m", 150  # the tests that mention the changed function, short
MUTATE_PACKAGE_LIMIT, MUTATE_PACKAGE_WAIT = "4m", 270  # the whole package, short; only for a break the targeted tests pass
FIELDS = ("systems", "part", "piece", "test", "package", "pieces")
GATE = os.path.join("qualification-gate", "src")
E2E = os.path.join(GATE, "e2e")
MODULE = "qualification-gate/src"  # the Go module, relative to the repository root, in posix form
MAIN_REFS = ("refs/heads/main", "main")
TEST_NAME = re.compile(r"Test\w*")
TEST_FUNC = re.compile(r"^func (Test\w*)\(\w+ \*testing\.T\)", re.MULTILINE)
FUNC_LINE = re.compile(r"^func (?:\([^)]*\)\s*)?(\w+)\(")


# The only tests that may skip, by system: each needs something that system does not have. Any other skip is red,
# and a new one is written here with its reason (26 December 2026).
MAY_SKIP = {"linux": (), "macos": (), "windows": (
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
        raise Refused(f'"part" must be small, e2e, one or mutate, not {part!r}')
    piece, test, package = data.get("piece"), data.get("test"), data.get("package")
    pieces = data.get("pieces")
    if part == "mutate":
        if pieces is None:
            pieces = MUTATE_PIECES
        if type(pieces) is not int or not 1 <= pieces <= MUTATE_MAX_PIECES:
            raise Refused(f'"pieces" must be a number from 1 to {MUTATE_MAX_PIECES} (the default is {MUTATE_PIECES}), not {pieces!r}')
    elif pieces is not None:
        raise Refused('"pieces" is for part mutate only')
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
    elif part == "mutate":
        if test is not None or package is not None:
            raise Refused('part mutate takes no "test" and no "package": it breaks every changed Go line')
        if systems != ["linux"]:
            raise Refused('part mutate runs on linux only: "systems" must be ["linux"]')
        if piece is not None and (type(piece) is not int or not 1 <= piece <= pieces):
            raise Refused(f'part mutate takes "piece", a number from 1 to {pieces}, or no piece for all of them')
    else:
        if not test or not package:
            raise Refused('part one needs "test" (the exact name) and "package" (., ./internal/... or ./e2e)')
        if piece is not None:
            raise Refused('part one takes no "piece"')
    return {"systems": systems, "part": part, "piece": piece, "test": test, "package": package, "pieces": pieces}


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


# Build constraints (26 December 2026). A test file is compiled on a system when its file name and its //go:build line let it, as
# `go test` reads them. The tags read here are the ones this repository uses; any other tag is refused, so a person reads it first.
SYSTEM_GOOS = {"linux": "linux", "macos": "darwin", "windows": "windows"}
SYSTEM_TAGS = {"linux": {"linux", "unix"}, "macos": {"darwin", "unix"}, "windows": {"windows"}}
OTHER_GOOS = {"aix", "android", "dragonfly", "freebsd", "illumos", "ios", "js", "netbsd", "openbsd", "plan9", "solaris", "wasip1"}
GOARCH = {"386", "amd64", "arm", "arm64", "loong64", "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le", "riscv64", "s390x", "wasm"}
TAG_TOKENS = re.compile(r"&&|\|\||[()!]|[A-Za-z0-9_.]+")


def file_holds(name, system):
    """The file name's constraint: a last _GOOS part (windows, linux, darwin) must be this system's; _unix is no constraint in Go."""
    parts = name[: -len("_test.go")].split("_")
    if parts[-1] in GOARCH:
        raise Refused(f"{name}: a file name with an architecture is not read by this plan")
    if len(parts) >= 2 and parts[-1] in set(SYSTEM_GOOS.values()) | OTHER_GOOS:
        return parts[-1] == SYSTEM_GOOS[system]
    return True


def build_holds(expression, system, where):
    """Whether a //go:build expression holds on a system: ! && || and parentheses over the known tags; any other tag is refused."""
    tokens = TAG_TOKENS.findall(expression)
    if "".join(tokens) != "".join(expression.split()):
        raise Refused(f"{where}: //go:build {expression} is not read by this plan")
    at = [0]

    def peek():
        return tokens[at[0]] if at[0] < len(tokens) else None

    def take():
        at[0] += 1
        return tokens[at[0] - 1]

    def term():
        if peek() == "!":
            take()
            return not term()
        if peek() == "(":
            take()
            value = disjunction()
            if peek() != ")":
                raise Refused(f"{where}: //go:build {expression} has an unclosed parenthesis")
            take()
            return value
        word = take() if peek() is not None else "(nothing)"
        if word not in SYSTEM_TAGS[system] and word not in {"windows", "unix", "linux", "darwin"} | OTHER_GOOS:
            raise Refused(f"{where}: //go:build {expression} names the tag {word}, which this plan does not read")
        return word in SYSTEM_TAGS[system]

    def conjunction():
        value = term()
        while peek() == "&&":
            take()
            value = term() and value
        return value

    def disjunction():
        value = conjunction()
        while peek() == "||":
            take()
            value = conjunction() or value
        return value

    value = disjunction()
    if at[0] != len(tokens):
        raise Refused(f"{where}: //go:build {expression} is not read by this plan")
    return value


def build_line(path):
    """The //go:build expression above the package clause of a Go file, or None."""
    with open(path, encoding="utf-8", errors="replace") as stream:
        for line in stream:
            if line.startswith("package "):
                break
            if line.startswith("//go:build "):
                return line[len("//go:build "):].strip()
    return None


def go_files(folder, recursive):
    """The _test.go files go test reads for a package folder, and its sub-packages when recursive."""
    if not os.path.isdir(folder):
        return []
    if not recursive:
        return [os.path.join(folder, name) for name in sorted(os.listdir(folder)) if name.endswith("_test.go")]
    found = []
    for here, dirs, files in os.walk(folder):
        dirs[:] = sorted(d for d in dirs if not d.startswith((".", "_")) and d != "testdata")
        found += [os.path.join(here, name) for name in sorted(files) if name.endswith("_test.go")]
    return found


def compiled_names(folders, system):
    """(compiled, not compiled) test function names of the packages in folders (path, recursive pairs) on one system."""
    compiled, seen = set(), set()
    for folder, recursive in folders:
        for path in go_files(folder, recursive):
            with open(path, encoding="utf-8") as stream:
                names = set(TEST_FUNC.findall(stream.read()))
            seen |= names
            name = os.path.basename(path)
            expression = build_line(path)
            if names and file_holds(name, system) and (expression is None or build_holds(expression, system, name)):
                compiled |= names
    return compiled, seen - compiled


def list_tests(root, system):
    """Every end-to-end test function this system compiles, read from its files at run time."""
    names, _ = compiled_names([(os.path.join(root, E2E), False)], system)
    if not names:
        raise Refused("no test functions were found in " + E2E + " for " + system)
    return sorted(names)


def small_tests(root, system):
    """Every test function of the small part's packages (the root package and ./internal/...) this system compiles."""
    names, _ = compiled_names([(os.path.join(root, GATE), False), (os.path.join(root, GATE, "internal"), True)], system)
    if not names:
        raise Refused("no test functions were found in " + GATE + " for " + system)
    return sorted(names)


def compiled_report(root):
    """The lines the plan prints: per system, how many tests of each part it compiles and the names it does not (26 December 2026)."""
    lines = []
    for system in SYSTEMS:
        e2e_compiled, e2e_left = compiled_names([(os.path.join(root, E2E), False)], system)
        small_compiled, small_left = compiled_names([(os.path.join(root, GATE), False), (os.path.join(root, GATE, "internal"), True)], system)
        for part, compiled, left in (("end-to-end", e2e_compiled, e2e_left), ("small", small_compiled, small_left)):
            lines.append(f"qualify: {system} compiles {len(compiled)} {part} tests and does not compile {len(left)}"
                         + (": " + ", ".join(sorted(left)) if left else ""))
    return lines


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
    if request["part"] == "mutate" and request["piece"] is None:
        return [{"part": "mutate", "piece": number, "test": None, "package": None, "pieces": request["pieces"]}
                for number in range(1, request["pieces"] + 1)]
    keys = ("part", "piece", "test", "package") + (("pieces",) if request["part"] == "mutate" else ())
    return [{key: request[key] for key in keys}]


def names_of(test):
    return [] if test is None else test if isinstance(test, list) else [test]


def label(job):
    names = names_of(job["test"])
    shown = names[0] + (f" and {len(names) - 1} more" if len(names) > 1 else "") if names else ""
    if job["part"] == "small":
        return ("small " + shown).strip()
    if job["part"] == "e2e":
        return f"e2e {job['piece']} of {PIECES}"
    if job["part"] == "mutate":
        return f"mutate {job['piece']} of {job['pieces']}"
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
    part, named = request["part"], names_of(request["test"])
    pattern = "^(" + "|".join(named) + ")$" if named else None
    if part == "small":  # with no name, every small test this system compiles must pass (26 December 2026)
        return True, [".", "./internal/..."], pattern, named or list(tests)
    if part == "e2e":  # every test of the piece must pass, or be one this system may skip
        names = split(tests)[request["piece"] - 1]
        return False, ["./e2e"], "^(" + "|".join(names) + ")$", names
    return False, [request["package"]], pattern, named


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
    for system in SYSTEMS:  # every system's pieces must fill, and every tag must be one this plan reads
        split(list_tests(root, system))
    matrix = matrix_for(request)
    print("qualify: " + ("qualify.json" if request else "no qualify.json: every part on every system")
          + f", {len(matrix['include'])} jobs")
    for line in compiled_report(root):
        print(line)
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
    problems, passed, skipped = [], set(), set()
    for event in events:
        action, name = event.get("Action"), event.get("Test")
        if action == "fail":
            problems.append("failed: " + (name or str(event.get("Package", "?"))))
        elif action == "pass" and name:
            passed.add(name)
        elif action == "skip" and name:
            skipped.add(name)
            if name not in MAY_SKIP[system]:
                problems.append(f"skipped: {name} is not among the tests that may skip on {system}")
    if code != 0:
        problems.append(f"go test exited with {code}")
    if not must and not passed:
        problems.append("no test ran and passed: zero tests is a failure")
    for name in must:  # a listed test passes, or it is one this system may skip; anything else is a test that did not run
        if name not in passed and not (name in skipped and name in MAY_SKIP[system]):
            problems.append(f"{name} did not run and pass: a name that matches no test is a failure")
    return problems


def subject_of(lines, line_no):
    """The name of the func that holds line line_no (1-based) of a Go file, or None for a line outside every func."""
    for index in range(line_no - 1, -1, -1):
        match = FUNC_LINE.match(lines[index])
        if match:
            return match.group(1)
        if index < line_no - 1 and lines[index].startswith("}"):
            return None
    return None


def tests_for(package_dir, subject):
    """The Test functions of a package whose text mentions the subject as a whole word (a grep of the *_test.go files)."""
    if not subject:
        return []
    word = re.compile(r"\b" + re.escape(subject) + r"\b")
    names = set()
    for entry in sorted(os.listdir(package_dir)):
        if not entry.endswith("_test.go"):
            continue
        with open(os.path.join(package_dir, entry), encoding="utf-8", errors="replace") as stream:
            text = stream.read()
        starts = [found.start() for found in re.finditer(r"^func ", text, re.MULTILINE)]
        for found in TEST_FUNC.finditer(text):
            following = [start for start in starts if start > found.start()]
            end = following[0] if following else len(text)
            if word.search(text, found.start(), end):
                names.add(found.group(1))
    return sorted(names)


def piece_members(patches, number, pieces):
    """The breaks of one piece: every break in exactly one piece, dealt out in plan order."""
    return [patch for index, patch in enumerate(patches) if index % pieces == number - 1]


def over_budget(started, now, budget=MUTATE_BUDGET):
    """True once a piece has used its budget: no new break starts then."""
    return now - started >= budget


def record_result(path, record):
    """Appends one break's result to the piece's file and prints it at once, so a piece that is cut off still tells what it did."""
    line = json.dumps(record, sort_keys=True)
    with open(path, "a", encoding="utf-8") as stream:
        stream.write(line + "\n")
    print("mutate result: " + line, flush=True)


def mutate_plan(root, base):
    """The breaks mutate_diff plans for the Go lines this change adds, kept to the Go module (26 December 2026)."""
    try:
        result = subprocess.run(["git", "diff", "-U0", f"{base}...HEAD", "--", "*.go"], cwd=root,
                                check=True, capture_output=True, text=True)
    except (OSError, subprocess.CalledProcessError) as error:
        raise Refused(f"git diff against {base} failed: {error}")
    plan = mutate_diff.make_plan(result.stdout)
    plan["patches"] = [patch for patch in plan["patches"] if patch["file"].startswith(MODULE + "/")]
    return plan


def mutate_one(root, gate, patch, scratch):
    """One break: apply it, build the package's test binary once, run the tests that mention its subject, and only when
    those pass run the whole package with the same binary. The file is restored whatever happens.
    Returns (verdict, stage, detail): verdict is noticed, unnoticed or stale."""
    target = os.path.join(root, patch["file"])
    package = "./" + posixpath.relpath(posixpath.dirname(patch["file"]), MODULE)
    folder = os.path.join(gate, package)
    with open(target, encoding="utf-8") as stream:
        subject = subject_of(stream.read().splitlines(), patch["line"])
    backup = os.path.join(scratch, f"{patch['id']}.orig")
    try:
        mutate_diff.apply_patch({"patches": [dict(patch, file=target)]}, patch["id"], backup)
    except (OSError, ValueError) as error:
        return "stale", "apply", str(error)
    try:
        binary = os.path.join(scratch, f"{patch['id']}.test")
        built = subprocess.run(["go", "test", "-c", "-o", binary, package], cwd=gate, capture_output=True,
                               text=True, timeout=MUTATE_BUILD_WAIT)
        if built.returncode != 0:
            return "noticed", "build", "the break does not compile"
        names = tests_for(folder, subject)
        if names:
            targeted = subprocess.run([binary, "-test.short", "-test.count=1", "-test.run", "^(" + "|".join(names) + ")$",
                                       "-test.timeout", MUTATE_TARGET_LIMIT], cwd=folder, capture_output=True,
                                      text=True, timeout=MUTATE_TARGET_WAIT)
            if targeted.returncode != 0:
                return "noticed", "targeted", f"{len(names)} tests mention {subject}"
        whole = subprocess.run([binary, "-test.short", "-test.count=1", "-test.timeout", MUTATE_PACKAGE_LIMIT],
                               cwd=folder, capture_output=True, text=True, timeout=MUTATE_PACKAGE_WAIT)
        if whole.returncode != 0:
            return "noticed", "package", "the package's tests"
        return "unnoticed", "package", "every test of the package passed"
    except subprocess.TimeoutExpired:
        return "noticed", "limit", "a build or run hit its limit"
    finally:
        mutate_diff.restore(backup, target)


def run_mutate(root, request):
    """One piece of the breaks. Each break is tried against its subject's tests and then, if those pass, the whole package.
    A piece writes each result as it finishes, stops starting breaks once its budget is spent, and always ends red,
    like every partial run (26 December 2026)."""
    base = os.environ.get("MUTATE_BASE", "")
    if not base:
        raise Refused("part mutate needs MUTATE_BASE: the commit the change starts from")
    if request["piece"] is None:
        raise Refused(f'part mutate in a run takes one "piece", from 1 to {request["pieces"]}')
    number, pieces = request["piece"], request["pieces"]
    mine = piece_members(mutate_plan(root, base)["patches"], number, pieces)
    gate = os.path.join(root, GATE)
    scratch = tempfile.mkdtemp(prefix="mutate-")
    results = os.path.join(os.environ.get("RUNNER_TEMP") or tempfile.gettempdir(), f"mutate-piece-{number}.jsonl")
    outcomes = {"noticed": [], "unnoticed": [], "stale": [], "not-run": []}
    started = time.monotonic()
    try:
        for patch in mine:
            text = f"#{patch['id']} {patch['file']}:{patch['line']} {patch['kind']}"
            record = {"id": patch["id"], "file": patch["file"], "line": patch["line"], "kind": patch["kind"]}
            if over_budget(started, time.monotonic()):
                record.update(verdict="not-run", stage=None, detail=f"the piece's {MUTATE_BUDGET // 60} minute budget was spent")
                outcomes["not-run"].append(text)
            else:
                began = time.monotonic()
                verdict_, stage, detail = mutate_one(root, gate, patch, scratch)
                record.update(verdict=verdict_, stage=stage, detail=detail, seconds=round(time.monotonic() - began, 1))
                outcomes[verdict_].append(text)
            record_result(results, record)
    finally:
        shutil.rmtree(scratch, ignore_errors=True)
    print(f"mutate piece {number} of {pieces}: {len(mine)} breaks, {len(outcomes['noticed'])} noticed, "
          f"{len(outcomes['unnoticed'])} unnoticed, {len(outcomes['not-run'])} not run, {len(outcomes['stale'])} stale")
    problems = []
    if outcomes["unnoticed"]:
        problems.append(f"{len(outcomes['unnoticed'])} break(s) no test noticed: " + "; ".join(outcomes["unnoticed"][:20]))
    if outcomes["not-run"]:
        problems.append(f"{len(outcomes['not-run'])} break(s) not run: the piece's budget was spent")
    if outcomes["stale"]:
        problems.append(f"{len(outcomes['stale'])} break(s) stale: the file changed since the plan")
    raise Refused(f"mutate piece {number} of {pieces} is partial by design and never passes: " + "; ".join(problems or ["no break was left unnoticed"]))


def run(root, entry_text):
    try:
        entry = json.loads(entry_text)
    except ValueError:
        raise Refused("the run was given no matrix entry")
    if not isinstance(entry, dict):
        raise Refused("the run was given no matrix entry")
    request = check_request({"systems": [entry.get("system")], **{key: entry.get(key) for key in FIELDS[1:]}})
    if request["part"] == "mutate":
        return run_mutate(root, request)
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")  # Windows writes cp1252 otherwise and stops at an arrow
    system = request["systems"][0]
    tests = small_tests(root, system) if request["part"] == "small" else list_tests(root, system)
    vet, packages, pattern, must = command(request, tests)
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
    shown = ", ".join(must) if len(must) <= 3 else f"{len(must)} tests"
    print("qualify: the run passed" + (f", {shown} ran and passed" if must else ""))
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
