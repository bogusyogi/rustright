#!/usr/bin/env python3
"""Runs the unittest files of .github/scripts that match a pattern, and fails on any test that was skipped (26 December 2026).

Usage: python3 .github/scripts/run_script_tests.py '*_test.py'   (or 'test_*.py'); the hosted job and the local list use this.
A skipped test did not run. On GitHub's runner the scratch folder and some tools are absent, so a skip there looked like a pass;
a skip is red unless it is named in SKIP_ALLOWED with its reason. SKIP_ALLOWED is empty: each skip is removed, not allowed.
"""
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SKIP_ALLOWED = {}  # test id suffix -> reason; empty on purpose


def main(argv):
    if len(argv) not in (2, 3):
        print("usage: run_script_tests.py PATTERN [FOLDER]", file=sys.stderr)
        return 2
    pattern = argv[1]
    folder = os.path.abspath(argv[2]) if len(argv) == 3 else HERE  # FOLDER: the tests of this run's own check (its test is a temporary folder)
    suite = unittest.defaultTestLoader.discover(start_dir=folder, pattern=pattern, top_level_dir=folder)
    result = unittest.TextTestRunner(verbosity=1).run(suite)
    print(f"{pattern}: {result.testsRun} tests, {len(result.skipped)} skipped, {len(result.failures) + len(result.errors)} failed")
    red = []
    if result.testsRun == 0:  # a renamed folder or a wrong pattern: zero tests is a failure, as qualify.py's verdict says (27 December 2026)
        red.append(f"no test matched {pattern!r} in {folder}: zero tests is a failure")
    for test, reason in result.skipped:
        allowed = [name for name in SKIP_ALLOWED if test.id().endswith(name)]
        if not allowed:
            red.append(f"skipped and not allowed: {test.id()}: {reason}")
    for line in red:
        print(line, file=sys.stderr)
    return 0 if result.wasSuccessful() and not red else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
