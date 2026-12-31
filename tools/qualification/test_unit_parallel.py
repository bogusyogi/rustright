import os
import importlib.util
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest

_spec = importlib.util.spec_from_file_location("unit_parallel", Path(__file__).with_name("unit_parallel.py"))
unit_parallel = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(unit_parallel)


class UnitParallelTests(unittest.TestCase):
    def test_partition_is_deterministic_and_exhaustive(self):
        names = ["TestSlow", "TestA", "TestB", "TestC"]
        first = unit_parallel.partition(names, 3, {"TestSlow": 9, "TestA": 2, "TestB": 1, "TestC": 1})
        self.assertEqual(first, unit_parallel.partition(names, 3, {"TestSlow": 9, "TestA": 2, "TestB": 1, "TestC": 1}))
        self.assertEqual(sorted(x for group in first for x in group), sorted(names))

    def test_wrapper_runs_each_top_level_test_once(self):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory) / "fake_test.py"
            fake.write_text('''#!/usr/bin/env python3
import re, sys
names = ["TestSlow", "TestA", "TestB", "TestC", "BenchmarkB", "ExampleC", "FuzzD"]
if any(x.startswith("-test.list=") for x in sys.argv):
    print("\\n".join(names)); raise SystemExit
print("x" * 200000)
pattern = next(x.split("=", 1)[1] for x in sys.argv if x.startswith("-test.run="))
for name in names:
    if re.fullmatch(pattern, name): print("--- PASS: " + name + " (0.01s)")
''', encoding="utf-8")
            fake.chmod(0o755)
            env = dict(os.environ, GATE_JOBS="3")
            result = subprocess.run([sys.executable, str(Path(unit_parallel.__file__)), sys.executable, str(fake), "-test.v"], env=env, text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.count("--- PASS:"), 6)

    def test_duplicate_inventory_is_rejected(self):
        with self.assertRaises(unit_parallel.RunnerError):
            unit_parallel.partition(["TestA", "TestA"], 2)

    def test_results_are_strict_but_subtests_and_test2json_control_bytes_are_allowed(self):
        unit_parallel._check_results(
            '\x00{"Action":"pass","Test":"TestA"}\n'
            '\x00{"Action":"pass","Test":"TestA/sub"}\n'
            '\x16--- PASS: TestB (0.01s)\n',
            {"TestA", "TestB"},
        )
        with self.assertRaises(unit_parallel.RunnerError):
            unit_parallel._check_results('--- PASS: TestA (0.01s)\n--- PASS: TestA (0.01s)\n', {"TestA"})
        with self.assertRaises(unit_parallel.RunnerError):
            unit_parallel._check_results('--- FAIL: TestA (0.01s)\n--- PASS: TestB (0.01s)\n', {"TestA", "TestB"})
        with self.assertRaises(unit_parallel.RunnerError):
            unit_parallel._check_results('--- PASS: TestA (0.01s)\n--- PASS: TestExtra (0.01s)\n', {"TestA"})

    def test_deadline_kills_child_process_tree(self):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory) / "hang.py"
            fake.write_text("#!/usr/bin/env python3\nimport time; time.sleep(2)\n", encoding="utf-8")
            fake.chmod(0o755)
            result = unit_parallel._run_children(sys.executable, [["TestA"]], [str(fake)], time.monotonic() + 0.1)
            self.assertEqual(result[0][0], 124)


if __name__ == "__main__":
    unittest.main()
