"""GATE_LEDGER=<a gate-ledger program> python3 -m unittest test_guard. Made-up repositories, ledgers and Gate logs only."""
import contextlib, hashlib, io, json, os, sqlite3, subprocess, tempfile, time, unittest

import guard

CRATE = "$ cargo build -p {c} --locked --release -vv\n{lines}    Finished `release` profile [optimized] target(s) in 1.18s\n"


def unit(name, features=("fast",), lint=False):
    cfg = " ".join(f"--cfg 'feature=\"{f}\"'" for f in features)
    return (f"   Compiling {name} v0.1.0 (/w/{name})\n     Running `/r/toolchains/1.100.1-aarch64-apple-darwin/bin/rustc --crate-name {name} --edition=2021 src/lib.rs "
            f"--crate-type lib --emit=dep-info,metadata,link -C opt-level=3 {cfg}`\n")


class Guard(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp, self.repo = tmp.name, os.path.join(tmp.name, "shop")
        os.makedirs(self.repo)
        self.git("init", "-q", "-b", "main")
        self.roots = [f"crates/{c}/src/lib.rs" for c in ("till", "stock")]
        for name in [*self.roots, "crates/deep/src/lib.rs", "Cargo.toml", "Cargo.lock"]:
            self.write(name, f"// {name}\n")
        self.commit("one")
        self.git("switch", "-q", "-c", "other")
        self.write("crates/deep/src/lib.rs", "// another\n")
        self.write("Cargo.lock", "# another\n")
        self.commit("two")
        self.git("switch", "-q", "main")
        for name in [*self.roots, "crates/deep/src/lib.rs", "Cargo.toml", "Cargo.lock"]:  # as after a warm-up of long ago
            os.utime(os.path.join(self.repo, name), (1_700_000_000, 1_700_000_000))
        self.snap = os.path.join(self.tmp, "before.json")
        self.assertEqual(self.ask("snap", self.repo, self.snap, "--reserved", "legion", "--reserved", "rightkit")[0], 0)

    def git(self, *args):
        env = dict(os.environ, GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@t", GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@t", GIT_CONFIG_GLOBAL=os.devnull)
        return subprocess.run(["git", "-C", self.repo, *args], check=True, capture_output=True, env=env).stdout.decode().strip()

    def write(self, name, text):
        at = os.path.join(self.repo, name)
        os.makedirs(os.path.dirname(at), exist_ok=True)
        with open(at, "w", encoding="utf-8", newline="\n") as f:
            f.write(text)

    def commit(self, what):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", what)

    def ask(self, *args):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = guard.main([str(a) for a in args])
        return code, out.getvalue()

    def refused(self, *why, touched=()):
        code, said = self.ask("same", self.repo, self.snap, "--touched", *touched)
        self.assertEqual(code, 3, said)
        for text in why:
            self.assertIn(text, said)

    # The checkout

    def test_a_checkout_left_alone_is_the_same(self):
        self.assertEqual(self.ask("same", self.repo, self.snap)[0], 0)
        self.assertEqual(self.ask("same", self.repo, self.snap)[0], 0)  # looking changes nothing

    def test_switched_away_and_back(self):
        head = self.git("rev-parse", "HEAD")
        self.git("switch", "-q", "other")
        self.git("switch", "-q", "main")
        self.assertEqual((self.git("rev-parse", "HEAD"), self.git("status", "--porcelain")), (head, ""))  # all that was looked at on 25 December
        self.refused("HEAD was moved 2 times since, even if it is back", "2 files have another time and were not declared")

    def test_five_switches_and_the_declared_files_touched_after_them(self):
        for _ in range(5):
            self.git("switch", "-q", "--detach", "other")
            self.git("switch", "-q", "main")
        for name in self.roots:
            os.utime(os.path.join(self.repo, name))
        self.refused("HEAD was moved 10 times", "2 files have another time", touched=self.roots)

    def test_a_switch_whose_reflog_was_cut(self):
        self.git("switch", "-q", "other")
        self.git("switch", "-q", "main")
        self.git("reflog", "expire", "--expire=now", "--all")
        self.refused("2 files have another time")

    def test_a_switch_to_a_branch_with_the_same_files(self):
        self.git("switch", "-q", "-c", "same-files")
        self.git("switch", "-q", "main")
        self.refused("HEAD was moved 2 times")

    def test_a_file_written_with_what_it_held(self):
        self.write("crates/deep/src/lib.rs", "// crates/deep/src/lib.rs\n")
        self.assertEqual(self.git("status", "--porcelain"), "")
        self.refused("1 files have another time and were not declared, such as crates/deep/src/lib.rs", touched=self.roots)

    def test_only_the_declared_files_may_be_touched(self):
        for name in self.roots:
            os.utime(os.path.join(self.repo, name))
        self.assertEqual(self.ask("same", self.repo, self.snap, "--touched", *self.roots)[0], 0)
        self.refused("2 files have another time")
        self.refused("declared as touched and not tracked", touched=[*self.roots, "crates/typo/src/lib.rs"])

    def test_an_edit_of_a_declared_file_is_no_touch(self):
        self.write(self.roots[0], "// edited\n")
        self.refused("1 files are not as committed", touched=self.roots)

    def test_a_new_file_and_a_file_that_is_gone(self):
        self.write("crates/deep/src/new.rs", "")
        self.refused("not as committed")
        os.remove(os.path.join(self.repo, "crates/deep/src/new.rs"))
        os.remove(os.path.join(self.repo, "Cargo.toml"))
        self.refused("1 tracked files came or went")

    def test_no_snapshot_without_a_reservation_or_of_a_changed_checkout(self):
        at = os.path.join(self.tmp, "second.json")
        for chats in [], ["legion"], ["legion", "legion"]:
            code, said = self.ask("snap", self.repo, at, *[x for c in chats for x in ("--reserved", c)])
            self.assertEqual((code, os.path.exists(at)), (3, False), said)
        self.write("Cargo.toml", "changed")
        self.assertEqual(self.ask("snap", self.repo, at, "--reserved", "legion", "--reserved", "rightkit")[0], 3)
        self.assertFalse(os.path.exists(at))

    # The work

    def ledger(self, name, steps, outcome="pass"):
        """steps: phase, crate, seconds, units as (package, features), fresh units"""
        at = os.path.join(self.tmp, name)
        db = sqlite3.connect(at)
        db.executescript("""create table run (id integer primary key, run_id text, outcome text);
            create table attempt (id integer primary key, run integer, phase text, crate text, seconds real, units_fresh integer);
            create table unit (attempt integer, package text, version text, role text, features text, profile text, state text);""")
        db.execute("insert into run values (1, 'r1', ?)", (outcome,))
        for n, (phase, crate, seconds, units, fresh) in enumerate(steps, 1):
            db.execute("insert into attempt values (?, 1, ?, ?, ?, ?)", (n, phase, crate, seconds, fresh))
            db.executemany("insert into unit values (?, ?, '0.1.0', 'lib', ?, 'opt-level=3', 'compiled')", [(n, p, f) for p, f in units])
        db.commit()
        db.close()
        return at, "r1"

    STEPS = [("app build", "till", 3.0, [("till", "fast")], 40), ("app build", "stock", 2.0, [("stock", "fast")], 40), ("test compile", "till", 5.0, [("till", "fast")], 40)]

    ROW = {"clock": 160, "watts": 45, "queue": 0, "busy": 30}

    def recording(self, name, rows):
        at = os.path.join(self.tmp, name)
        with open(at, "w", encoding="utf-8") as f:
            for row in rows:
                f.write(json.dumps(row) + "\n")
            f.write('{"t": 11')  # the recording was stopped in the middle of a line
        return at, 1000, 1099

    def judged(self, steps, samples=None, outcome="pass"):
        base, run = self.ledger("base.db", self.STEPS), self.ledger("run.db", steps, outcome)
        good = [dict(self.ROW, t=1000 + i) for i in range(100)]
        before, now = self.recording("base.jsonl", good), self.recording("samples.jsonl", good if samples is None else samples)
        for name in self.roots:
            os.utime(os.path.join(self.repo, name))
        return self.ask("judge", self.repo, self.snap, "--touched", *self.roots, "--base", *base, "--run", *run, "--base-samples", *before, "--samples", *now)

    def test_the_same_work_is_comparable_whatever_time_it_took(self):
        code, said = self.judged([(p, c, s * 3, u, f) for p, c, s, u, f in self.STEPS])
        self.assertEqual(code, 0, said)
        self.assertIn("app build: 5.0 s in the base run, 15.0 s now", said)

    def test_more_units_are_other_work(self):
        code, said = self.judged([*self.STEPS[:1], ("app build", "stock", 90.0, [("stock", "fast")] + [(f"dep{i}", "") for i in range(46)], 2), self.STEPS[2]])
        self.assertEqual(code, 3)
        self.assertIn("46 units more than the base run (app build 46)", said)

    def test_as_many_units_and_not_the_same(self):
        for units, why in ([("other", "fast")], "such as other"), ([("stock", "big,fast")], "with [big,fast]"):
            with self.subTest(why):
                code, said = self.judged([self.STEPS[0], ("app build", "stock", 2.0, units, 40), self.STEPS[2]])
                self.assertEqual(code, 3, said)
                self.assertIn("1 units more", said)
                self.assertIn("1 units fewer", said)
                self.assertIn(why, said)
            for name in "base.db", "run.db":
                os.remove(os.path.join(self.tmp, name))

    def test_a_unit_that_moved_to_another_phase(self):
        code, said = self.judged([self.STEPS[0], self.STEPS[1], ("lint", "till", 5.0, [("till", "fast")], 40)])
        self.assertEqual(code, 3)
        self.assertIn("other steps", said)

    def test_a_run_that_failed_or_compiled_nothing(self):
        self.assertIn("the timed run ended as fail", self.judged(self.STEPS, outcome="fail")[1])
        for name in "base.db", "run.db":
            os.remove(os.path.join(self.tmp, name))
        self.assertIn("the timed run compiled nothing", self.judged([(p, c, s, [], f) for p, c, s, _, f in self.STEPS])[1])

    def test_the_machine_must_be_recorded_over_the_whole_run(self):
        row = self.ROW
        for samples, why in (([], "nothing was recorded"), ([dict(row, t=1000 + i) for i in range(50)], "misses 50 s"), ([dict(row, t=1000 + i, watts=None) for i in range(100)], "lacks watts")):
            with self.subTest(why):
                code, said = self.judged(self.STEPS, samples)
                self.assertEqual(code, 3, said)
                self.assertIn(why, said)
            for name in "base.db", "run.db":
                os.remove(os.path.join(self.tmp, name))

    def test_a_machine_that_is_held_back_is_another_machine(self):
        for held, why in ({"watts": 30}, "another watts: median 45 in the base run, 30 now"), ({"clock": 98}, "another clock: median 160 in the base run, 98 now"):
            with self.subTest(why):
                code, said = self.judged(self.STEPS, [dict(self.ROW, t=1000 + i, **(held if i > 25 else {})) for i in range(100)])  # full power for the first 25 s
                self.assertEqual(code, 3, said)
                self.assertIn(why, said)
            for name in "base.db", "run.db":
                os.remove(os.path.join(self.tmp, name))
        self.assertEqual(self.judged(self.STEPS, [dict(self.ROW, t=1000 + i, watts=42) for i in range(100)])[0], 0)

    def test_a_switch_during_the_run_spoils_the_same_work(self):
        self.git("switch", "-q", "other")
        self.git("switch", "-q", "main")
        code, said = self.judged(self.STEPS)
        self.assertEqual(code, 3)
        self.assertIn("HEAD was moved 2 times", said)

    def test_the_unchanged_build(self):
        warm = [(p, c, 0.1, [], 41) for p, c, *_ in self.STEPS]
        self.assertEqual(self.ask("idle", *self.ledger("warm.db", warm))[0], 0)
        code, said = self.ask("idle", *self.ledger("cold.db", self.STEPS))
        self.assertEqual(code, 3)
        self.assertIn("compiled 3 units", said)
        code, said = self.ask("idle", *self.ledger("stored.db", [(p, c, 0.1, [], 0) for p, c, *_ in self.STEPS]))  # stored passes: Cargo never ran
        self.assertEqual(code, 3)
        self.assertIn("Cargo was not asked", said)

    def test_real_ledgers_of_made_up_gate_logs(self):
        self.assertTrue(os.environ.get("GATE_LEDGER"), "set GATE_LEDGER to a gate-ledger program: without it nothing shows that the guard reads real ledgers")
        def home(name, features):
            at = os.path.join(self.tmp, name)
            for n, crate in enumerate(("till", "stock")):
                job = f"{1_700_000_000_000_000_000 + n:020d}-abc123"
                files = {f"jobs/{job}/run": "run-1", f"jobs/{job}/01-build-1.log": CRATE.format(c=crate, lines="       Fresh deep v0.1.0 (/w/deep)\n" + (unit(crate, features) if features else ""))}
                key = hashlib.sha256(job.encode()).hexdigest()
                files[f"cache/{key[:2]}/{key}.json"] = json.dumps({"id": f"repo/{crate}/build:1", "job": job, "status": "pass", "first_commit": "c0", "seconds": 1.5})
                files["runs/run-1.json"] = json.dumps({"run_id": "run-1", "state": "pass", "status": "pass", "commit": "c0", "folder": "/w", "route": "build", "pid": 1, "started_at": "2026-12-25T01:00:00Z", "finished_at": "2026-12-25T01:01:00Z"})
                for path, text in files.items():
                    path = os.path.join(at, path)
                    os.makedirs(os.path.dirname(path), exist_ok=True)
                    with open(path, "w", encoding="utf-8") as f:
                        f.write(text)
            db = os.path.join(self.tmp, name + ".sqlite")
            subprocess.run([os.environ["GATE_LEDGER"], "sync", "--home", at, "--db", db], check=True, capture_output=True)
            return guard.ledger(db, "run-1")
        base, same, other, warm = home("base", ["fast"]), home("again", ["fast"]), home("other", ["fast", "big"]), home("warm", None)
        self.assertEqual(sum(base["units"].values()), 2)
        self.assertEqual(guard.work(base, same), [])
        self.assertIn("with [big,fast]", " ".join(guard.work(base, other)))
        self.assertEqual(guard.idle(warm), [])
        self.assertTrue(guard.idle(base))


if __name__ == "__main__":
    unittest.main()
