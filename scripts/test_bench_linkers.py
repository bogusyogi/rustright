"""Tests for scripts/bench_linkers.py. Run: python3 -m unittest discover -s scripts -p 'test_*.py'"""

import json
import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import bench_linkers as b  # noqa: E402


class Variants(unittest.TestCase):
    def test_builtins_and_custom_in_order(self):
        got = b.parse_variants("default,lld", ["mold=-C link-arg=-fuse-ld=mold"], "Linux")
        self.assertEqual([v["name"] for v in got], ["default", "lld", "mold"])
        self.assertEqual(got[1]["rustflags"], ["-C", "link-arg=-fuse-ld=lld"])
        self.assertEqual(got[2]["rustflags"], ["-C", "link-arg=-fuse-ld=mold"])

    def test_lld_per_platform(self):
        self.assertEqual(b.lld_variant("Darwin")["probe"], "ld64.lld")
        self.assertEqual(b.lld_variant("Windows")["rustflags"], ["-C", "linker=rust-lld"])

    def test_unknown_duplicate_and_malformed_are_refused(self):
        for names, custom in (("wild", []), ("default,default", []), ("default", ["=x"]), ("default", ["a b=x"]), ("", [])):
            with self.assertRaises(b.HarnessError, msg=(names, custom)):
                b.parse_variants(names, custom, "Linux")

    def test_rustflags_are_extended_never_replaced(self):
        variant = b.parse_variants("lld", [], "Linux")[0]
        env = b.variant_environment({"RUSTFLAGS": "-C debuginfo=1", "X": "y"}, variant)
        self.assertEqual(env["RUSTFLAGS"], "-C debuginfo=1 -C link-arg=-fuse-ld=lld")
        self.assertEqual(env["X"], "y")
        default = b.parse_variants("default", [], "Linux")[0]
        self.assertNotIn("RUSTFLAGS", b.variant_environment({}, default))

    def test_broker_runner_refuses_flag_changing_variants(self):
        with self.assertRaises(b.HarnessError):
            b.refuse_under_broker("rustright", b.parse_variants("default,lld", [], "Linux"))
        b.refuse_under_broker("rustright", b.parse_variants("default", [], "Linux"))
        b.refuse_under_broker("cargo", b.parse_variants("default,lld", [], "Linux"))

    def test_config_rustflags_detected(self):
        with tempfile.TemporaryDirectory() as d:
            ws = Path(d)
            self.assertFalse(b.config_sets_rustflags(ws))
            (ws / ".cargo").mkdir()
            (ws / ".cargo" / "config.toml").write_text('[build]\nrustflags = ["-Dwarnings"]\n')
            self.assertTrue(b.config_sets_rustflags(ws))


class Measurements(unittest.TestCase):
    def test_tree_rss_sums_descendants_only(self):
        ps = "1 0 100\n10 1 200\n11 10 300\n12 10 400\n20 1 5000\nbad line\n"
        self.assertEqual(b.tree_rss_bytes(ps, 10), (200 + 300 + 400) * 1024)
        self.assertEqual(b.tree_rss_bytes(ps, 99), 0)

    def test_receipt_metrics_from_status_output(self):
        status = json.dumps({"type": "STATUS", "job": {"receipt": {"runMs": 1234, "lockWaitMs": 0,
                 "resources": {"peakRssBytes": 987654}, "check": {"status": "passed", "durationMs": 55, "cached": True}}}})
        got = b.receipt_metrics("noise\n" + status + "\n")
        self.assertEqual((got["runMs"], got["peakRssBytes"], got["checkMs"], got["checkCached"]), (1234, 987654, 55, True))
        self.assertEqual(b.receipt_metrics("not json")["status"], "unreadable")

    def test_summary(self):
        self.assertEqual(b.summarize([3.0, 1.0, 2.0]), {"n": 3, "median": 2.0, "min": 1.0, "max": 3.0})
        self.assertEqual(b.summarize([]), {"n": 0})


class Safety(unittest.TestCase):
    def test_edit_restores_bytes(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "lib.rs"
            f.write_bytes(b"pub fn a() {}\n")
            edit = b.Edit(f, "append-comment")
            edit.apply()
            self.assertIn(b"rustright-bench edit 1", f.read_bytes())
            edit.restore()
            self.assertEqual(f.read_bytes(), b"pub fn a() {}\n")
            touch = b.Edit(f, "touch")
            touch.apply()
            self.assertEqual(f.read_bytes(), b"pub fn a() {}\n")

    def test_scratch_inside_workspace_or_foreign_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            ws = Path(d) / "ws"
            ws.mkdir()
            with self.assertRaises(b.HarnessError):
                b.prepare_scratch(ws / "scratch", ws)
            foreign = Path(d) / "foreign"
            foreign.mkdir()
            (foreign / "keep.txt").write_text("x")
            with self.assertRaises(b.HarnessError):
                b.prepare_scratch(foreign, ws)
            ok = Path(d) / "ok"
            b.prepare_scratch(ok, ws)
            b.prepare_scratch(ok, ws)  # its own marker makes a rerun fine
            self.assertTrue((ok / b.SCRATCH_MARKER).is_file())


class ManagedWorkspace(unittest.TestCase):
    """GB-87: a managed workspace is refused before any write or spawn, and a concurrent edit is never overwritten."""

    def test_a_managed_checkout_is_refused_with_zero_writes_and_spawns(self):
        import io
        from contextlib import redirect_stderr
        from unittest import mock

        with tempfile.TemporaryDirectory() as d:
            ws = Path(d) / "checkout"
            (ws / "src").mkdir(parents=True)
            (ws / ".git").mkdir()
            (ws / "Cargo.toml").write_text('[package]\nname = "x"\n')
            lib = ws / "src" / "lib.rs"
            lib.write_bytes(b"pub fn a() {}\n")
            before = (lib.read_bytes(), lib.stat().st_mtime_ns)
            out, scratch = Path(d) / "out" / "r.json", Path(d) / "scratch"
            boom = mock.Mock(side_effect=AssertionError("a managed workspace must spawn nothing"))
            with mock.patch.object(b.subprocess, "Popen", boom), mock.patch.object(b.subprocess, "run", boom):
                for runner, extra in (("rustright", []), ("cargo", ["--scratch", str(scratch)])):
                    env = {"RUSTRIGHT_CONTROL_ROOT": str(Path(d) / "control")}
                    (Path(d) / "control").mkdir(exist_ok=True)
                    (Path(d) / "control" / "config.json").write_text("{}")
                    with mock.patch.dict(os.environ, env), redirect_stderr(io.StringIO()) as err:
                        code = b.main(["--workspace", str(ws), "--out", str(out), "--runner", runner, *extra])
                    self.assertEqual(code, 2, runner)
                    self.assertIn("refusing a managed workspace", err.getvalue(), runner)
            boom.assert_not_called()
            self.assertEqual((lib.read_bytes(), lib.stat().st_mtime_ns), before, "the source was not touched")
            self.assertFalse(out.exists() or out.parent.exists() or scratch.exists(), "nothing was written")

    def test_managed_detection_follows_the_runner_and_the_host(self):
        with tempfile.TemporaryDirectory() as d:
            plain = Path(d) / "plain"
            plain.mkdir()
            checkout = Path(d) / "checkout" / "crates" / "x"
            checkout.mkdir(parents=True)
            (Path(d) / "checkout" / ".git").mkdir()
            home = str(Path(d) / "home")
            self.assertIsNone(b.managed_workspace(plain, "rustright", "Linux", {}, home), "no checkout, nothing managed")
            self.assertIsNotNone(b.managed_workspace(checkout, "rustright", "Linux", {}, home), "the broker runner always runs on a checkout")
            self.assertIsNone(b.managed_workspace(checkout, "cargo", "Linux", {}, home), "a CI checkout with no broker installed is not managed")
            control = Path(d) / "control"
            control.mkdir()
            env = {"RUSTRIGHT_CONTROL_ROOT": str(control)}
            self.assertIsNone(b.managed_workspace(checkout, "cargo", "Linux", env, home), "a named root without a config is no broker")
            (control / "config.json").write_text("{}")
            self.assertIsNotNone(b.managed_workspace(checkout, "cargo", "Linux", env, home))
            mac = Path(home) / "Library" / "Application Support" / "RightKit" / "build-control"
            mac.mkdir(parents=True)
            (mac / "config.json").write_text("{}")
            self.assertIsNotNone(b.managed_workspace(checkout, "cargo", "Darwin", {}, home))

    def test_a_concurrent_edit_survives_byte_for_byte(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "lib.rs"
            f.write_bytes(b"pub fn a() {}\n")
            edit = b.Edit(f, "append-comment")
            edit.apply()
            f.write_bytes(b"pub fn a() {}\n// somebody else's edit\n")
            with self.assertRaises(b.HarnessError):
                edit.restore()
            self.assertEqual(f.read_bytes(), b"pub fn a() {}\n// somebody else's edit\n", "the other writer's bytes are kept")
            # An edit made before the harness applies its own is never written over.
            g = Path(d) / "main.rs"
            g.write_bytes(b"fn main() {}\n")
            late = b.Edit(g, "append-comment")
            g.write_bytes(b"fn main() { /* mine */ }\n")
            with self.assertRaises(b.HarnessError):
                late.apply()
            self.assertEqual(g.read_bytes(), b"fn main() { /* mine */ }\n")


class BoundedWork(unittest.TestCase):
    @unittest.skipUnless(os.name == "posix", "process groups")
    def test_a_command_past_its_timeout_is_killed_with_its_tree_and_its_output_is_bounded(self):
        with tempfile.TemporaryDirectory() as d:
            pid_file = Path(d) / "pid"
            script = f"echo $$ > '{pid_file}'; python3 -c \"import sys; sys.stdout.write('x' * 3000000); sys.stdout.flush()\"; sleep 60"
            started = time_now()
            result = b.run_step(["sh", "-c", script], Path(d), dict(os.environ), "cargo", 0.05, Path(d), timeout=1.5)
            self.assertLess(time_now() - started, 30)
            self.assertTrue(result.get("timedOut"), result)
            self.assertNotEqual(result["exitCode"], 0)
            self.assertLessEqual(len(result["outputTail"]), 4000, "retained output is bounded")
            pid = int(pid_file.read_text())
            gone = False
            for _ in range(50):
                try:
                    os.kill(pid, 0)
                except OSError:
                    gone = True
                    break
                time_sleep(0.1)
            self.assertTrue(gone, "the owned process was reaped")

    def test_a_malformed_wrong_id_or_failed_receipt_is_never_a_measurement(self):
        good = json.dumps({"type": "STATUS", "job": {"id": "r1", "state": "SUCCEEDED", "receipt": {"runMs": 5}}})
        self.assertEqual(b.validate_receipt(good, "r1")["status"], "ok")
        self.assertEqual(b.validate_receipt(good, "r2")["status"], "invalid", "another request's receipt")
        self.assertEqual(b.validate_receipt("not json", "r1")["status"], "invalid")
        self.assertEqual(b.validate_receipt(json.dumps({"job": {"receipt": {"runMs": 5}}}), "r1")["status"], "invalid", "a receipt that names no request")
        failed = json.dumps({"job": {"id": "r1", "state": "FAILED", "receipt": {"runMs": 5}}})
        self.assertEqual(b.validate_receipt(failed, "r1")["status"], "invalid")

    def test_samples_carry_their_spread(self):
        got = b.spread([1.0, 3.0])
        self.assertEqual((got["n"], got["samples"], got["range"]), (2, [1.0, 3.0], 2.0))
        self.assertEqual(b.spread([]), {"n": 0, "samples": []})


def time_now():
    import time

    return time.monotonic()


def time_sleep(seconds):
    import time

    time.sleep(seconds)


@unittest.skipUnless(shutil.which("cargo") and os.name == "posix" and os.environ.get("RUSTRIGHT_BENCH_SMOKE") == "1",
                     "set RUSTRIGHT_BENCH_SMOKE=1 on a host where plain cargo is allowed")
class CargoRunnerSmoke(unittest.TestCase):
    def test_tiny_crate_default_and_lld(self):
        with tempfile.TemporaryDirectory() as d:
            ws = Path(d) / "tiny"
            (ws / "src").mkdir(parents=True)
            (ws / "Cargo.toml").write_text('[package]\nname = "tiny"\nversion = "0.1.0"\nedition = "2021"\n')
            (ws / "src" / "main.rs").write_text('fn main() { println!("hi"); }\n')
            out = Path(d) / "out.json"
            code = b.main(["--workspace", str(ws), "--out", str(out), "--runner", "cargo", "--scratch", str(Path(d) / "s"),
                           "--variants", "default,lld", "--repeat", "1", "--edit-mode", "append-comment"])
            self.assertEqual(code, 0)
            report = json.loads(out.read_text())
            self.assertEqual(report["schema"], b.SCHEMA)
            default = report["variants"][0]
            self.assertEqual(default["status"], "ok")
            self.assertEqual(set(default["summary"]), {"cold-build", "noop-build", "edit-check", "edit-build"})
            self.assertGreater(default["steps"]["cold-build"][0]["memory"]["peakTreeRssBytes"], 0)
            self.assertGreater(default["disk"]["logicalBytes"], 0)
            self.assertIn(report["variants"][1]["status"], ("ok", "unavailable"))
            self.assertEqual((ws / "src" / "main.rs").read_text(), 'fn main() { println!("hi"); }\n')


if __name__ == "__main__":
    unittest.main()
