"""Regression witness for historical audit exceptions and active bypass detection."""
import pathlib
import shutil
import subprocess
import tempfile
import unittest


class CacheBypassScanner(unittest.TestCase):
    def test_only_pinned_historical_records_are_excluded(self):
        source = pathlib.Path(__file__).with_name("check-gate-cache-bypass.sh")
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            subprocess.run(["git", "init", "-q", tmp], check=True)
            (root / "scripts").mkdir()
            script = root / "scripts" / source.name
            shutil.copyfile(source, script)
            audit = root / "docs/audits/loop-2026-11-10"
            audit.mkdir(parents=True)
            flag = "--no" + "-cache"
            env = "RK_GATE_CACHE" + "=0"
            (audit / "SSOT.md").write_text(f"Prior incident: gate {flag}, {env}\n")
            subprocess.run(["git", "-C", tmp, "add", "."], check=True)

            def scan():
                return subprocess.run(["bash", str(script)], capture_output=True, text=True)

            self.assertEqual(scan().returncode, 0)
            for path, text in [(root / "active.sh", f"gate {flag}\n"),
                               (audit / "new.sh", f"{env} gate run\n"),
                               (root / "README.md", f"gate {flag}\n")]:
                path.write_text(text)
                subprocess.run(["git", "-C", tmp, "add", str(path)], check=True)
                result = scan()
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn(path.name, result.stderr)
                subprocess.run(["git", "-C", tmp, "rm", "-f", str(path)], check=True)


if __name__ == "__main__":
    unittest.main()
