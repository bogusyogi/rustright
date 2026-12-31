"""Windows ``go test -exec`` runner for bounded top-level unit-test parallelism.

Go supplies one compiled test executable per package. This wrapper inventories
that executable, partitions whole top-level tests, and runs bounded child
processes. It never splits a test's subtests.
"""

from __future__ import annotations

import json
import os
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import re
import subprocess
import sys
import time


TEST_NAME = re.compile(r"^(?:Test|Example|Fuzz)\w*$")
RESULT_LINE = re.compile(r"^--- (PASS|FAIL|SKIP): (\w+) \(")

# Source-controlled weights from the supplied Dell run. Unknown tests retain a
# deterministic unit weight; these values are only scheduling hints.
SLOW_WEIGHTS = {
    "TestAFailedStepNamesEachProgram": 47.30,
    "TestTheCIRefIsABranchNameAndCIHasNoOtherKey": 22.13,
    "TestFetchDeadlineBoundsDefaultDiskFingerprint": 15.87,
    "TestFetchDeadlineBoundsInitialManifestCheck": 13.93,
    "TestCargoFetchRequiresTheSelectedRegularPinBytes": 12.68,
    "TestFetchDeadlineBoundsExplicitCheckoutPin": 11.72,
    "TestFetchDeadlineBoundsCommittedPlanBlobRead": 11.33,
    "TestFetchRefusesIgnoredUncommittedCargoAncestorConfig": 11.18,
    "TestPackagesOfOneLockAreFetchedOnce": 10.66,
    "TestStandardRightKitNativeReleaseOwner": 10.41,
    "TestFetchDeadlineBoundsRepositoryDiscovery": 10.29,
    "TestFetchRefusesIgnoredUncommittedGoInputs": 9.87,
    "TestPlanningDoesNotStartAGitProcessPerCheck": 8.66,
    "TestOneDirectoryExclusionTracksTheSelectedTree": 8.34,
    "TestFetchGoProbeSpendingBudgetStopsNextWorkspace": 7.74,
    "TestStandardOrphanedLockMember_Issue35": 7.37,
    "TestExplicitRustcCannotBorrowLegacyRetainedCompilerProof": 6.69,
    "TestStandardCommandReadsTheTrackedFilesAsTheyAre": 6.64,
}


class RunnerError(RuntimeError):
    pass


def _replace_run(args: list[str], value: str) -> list[str]:
    out = [arg for arg in args if not arg.startswith("-test.run=")]
    out.append("-test.run=" + value)
    return out


def _list(exe: str, args: list[str], deadline: float) -> list[str]:
    list_args = [arg for arg in args if not arg.startswith(("-test.run=", "-test.list="))]
    list_args.append("-test.list=.*")
    left = max(0.1, deadline - time.monotonic())
    try:
        result = subprocess.run([exe, *list_args], capture_output=True, text=True, encoding="utf-8", errors="strict", timeout=left, check=False)
    except subprocess.TimeoutExpired as exc:
        raise RunnerError("test inventory exceeded the overall deadline") from exc
    if result.returncode:
        sys.stdout.write(result.stdout)
        sys.stderr.write(result.stderr)
        raise RunnerError(f"test inventory failed with exit {result.returncode}")
    # -test.run includes fuzz seed corpora & runnable examples. Benchmarks
    # require -test.bench and are not part of the original unit command.
    names = [line.removeprefix("\x16") for line in result.stdout.splitlines()]
    names = [name for name in names if TEST_NAME.fullmatch(name)]
    if not names:
        raise RunnerError("test inventory was empty")
    return names


def partition(names: list[str], workers: int, weights: dict[str, float] | None = None) -> list[list[str]]:
    if not names or len(names) != len(set(names)):
        raise RunnerError("inventory contains missing or duplicate names")
    if workers < 1:
        raise RunnerError("worker count must be positive")
    weights = weights or {}
    bins: list[list[str]] = [[] for _ in range(min(workers, len(names)))]
    loads = [0.0] * len(bins)
    for name in sorted(names, key=lambda n: (-weights.get(n, 1.0), n)):
        slot = min(range(len(bins)), key=lambda i: (loads[i], i))
        bins[slot].append(name)
        loads[slot] += weights.get(name, 1.0)
    return bins


def _stop(proc: subprocess.Popen[str]) -> None:
    if proc.poll() is not None:
        return
    if os.name == "nt":
        subprocess.run(["taskkill", "/PID", str(proc.pid), "/T", "/F"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False)
    else:
        try:
            os.killpg(proc.pid, 9)
        except ProcessLookupError:
            proc.kill()


def _run_args(args: list[str], group: list[str]) -> list[str]:
    pattern = "^(" + "|".join(sorted(group)) + ")$"
    child = _replace_run(args, pattern)
    if os.name == "nt" and sum(len(arg) + 1 for arg in child) > 24000:
        raise RunnerError("Windows test selector exceeds CreateProcess argument limit")
    return child


def _run_child(command: list[str], deadline: float) -> tuple[int, str, str]:
    flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == "nt" else 0
    with subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          text=True, encoding="utf-8", errors="replace", creationflags=flags,
                          start_new_session=(os.name != "nt")) as proc:
        try:
            out, err = proc.communicate(timeout=max(0, deadline - time.monotonic()))
            return proc.returncode, out, err
        except subprocess.TimeoutExpired:
            _stop(proc)
            out, err = proc.communicate()
            return 124, out, err + "\ngate unit runner: overall deadline exceeded\n"


def _run_children(exe: str, groups: list[list[str]], args: list[str], deadline: float) -> list[tuple[int, str, str]]:
    commands = [[exe, *_run_args(args, group)] for group in groups]
    # Drain every output pipe immediately. Verbose suites exceed Windows' pipe buffer.
    with ThreadPoolExecutor(max_workers=len(groups)) as pool:
        jobs = [pool.submit(_run_child, cmd, deadline) for cmd in commands]
        return [job.result() for job in jobs]


def _check_results(output: str, expected: set[str]) -> None:
    seen: list[str] = []
    failed: list[str] = []
    extra: list[str] = []
    for line in output.splitlines():
        match = RESULT_LINE.match(line.removeprefix("\x16"))
        if match:
            name, action = match.group(2), match.group(1)
            if name in expected:
                seen.append(name)
                if action == "FAIL": failed.append(name)
            elif not any(name.startswith(parent + "/") for parent in expected):
                extra.append(name)
            continue
        try:
            event = json.loads(line.lstrip("\x00"))
        except json.JSONDecodeError:
            continue
        if isinstance(event, dict) and event.get("Action") in {"pass", "fail", "skip"}:
            name = str(event.get("Test", ""))
            if name in expected:
                seen.append(name)
                if event["Action"] == "fail": failed.append(name)
            elif name and not any(name.startswith(parent + "/") for parent in expected):
                extra.append(name)
    duplicates = sorted(name for name, count in Counter(seen).items() if count > 1)
    missing = sorted(expected - set(seen))
    if missing or duplicates or extra or failed:
        raise RunnerError(f"test result mismatch; missing={missing}, duplicate={duplicates}, extra={sorted(set(extra))}, failed={sorted(set(failed))}")


def main(argv: list[str]) -> int:
    from bundle import hosted
    hosted(os.environ.get('EXPECTED_SHA'))
    if len(argv) < 2:
        print("usage: unit_parallel.py TEST_EXECUTABLE [args...]", file=sys.stderr)
        return 2
    exe, args = argv[1], argv[2:]
    # Gate's two unit entries allow at most nine minutes, including inventory.
    deadline = time.monotonic() + 540
    try:
        names = _list(exe, args, deadline)
        workers = min(4, max(1, int(os.environ.get("GATE_JOBS", "3"))))
        bins = partition(names, workers, SLOW_WEIGHTS)
        results = _run_children(exe, bins, args, deadline)
        sys.stdout.write("".join(out for _, out, _ in results))
        sys.stderr.write("".join(err for _, _, err in results))
        for group, (code, out, _) in zip(bins, results):
            if code:
                return code
            _check_results(out, set(group))
        return 0
    except RunnerError as exc:
        print(f"unit_parallel.py: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
