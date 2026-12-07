"""Independent reviewer witnesses. The supplied acceptance tests are unchanged."""
import json
import os
import shutil
import subprocess
import unittest
import test_gate as t

class ReviewRegressions(t.Base):
    def test_deleted_target_is_not_an_identical_pass(self):
        self.make_toy()
        self.start_services()
        self.full_pass('build')
        target = t.util.p('builds', t.commit.repo_key(self.repo), 'target', 'ws1')
        shutil.rmtree(target)
        # Even an empty directory recreated by an external tool is not the target we certified.
        os.makedirs(target)
        code, reply = self.run_json('build')
        self.assertEqual((code, reply['status']), (0, 'queued'), reply)
        self.assertEqual([j['workspace'] for j in reply['jobs']], ['ws1'])
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(self.artifact('ws1', 'ws1-build'), 'one\n')
        code, reply = self.run_json('build')
        self.assertEqual((code, reply['status'], reply['jobs']), (0, 'pass', []))

    def test_deleted_output_is_built_again(self):
        self.make_toy()
        self.start_services()
        self.full_pass('build')
        path = t.util.p('builds', t.commit.repo_key(self.repo), 'target', 'ws1', 'ws1-build.out')
        os.unlink(path)
        code, reply = self.run_json('build')
        self.assertEqual((code, reply['status']), (0, 'queued'), reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(self.artifact('ws1', 'ws1-build'), 'one\n')
        code, reply = self.run_json('build')
        self.assertEqual((code, reply['status'], reply['jobs']), (0, 'pass', []))

    def test_same_size_target_replacement_is_not_reused(self):
        self.make_toy()
        self.start_services()
        self.full_pass("build")
        artifact = t.util.p("builds", t.commit.repo_key(self.repo), "target", "ws1", "ws1-build.out")
        old_time = os.stat(artifact).st_mtime_ns
        with open(artifact, "rb") as stream:
            original = stream.read()
        with open(artifact, "wb") as stream:
            stream.write(b"bad" + original[3:])
        self.assertEqual(os.path.getsize(artifact), len(original))
        os.utime(artifact, ns=(old_time + 2000000000, old_time + 2000000000))
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"]), (0, "queued"), reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(self.artifact("ws1", "ws1-build"), "one\n")

    def test_a_product_changed_with_its_size_time_and_mode_kept_is_not_reused(self):
        # Owner ruling, 7 December 2026: reused outputs are checked by content.
        self.make_toy()
        self.start_services()
        self.full_pass("build")
        artifact = t.util.p("builds", t.commit.repo_key(self.repo), "target", "ws1", "ws1-build.out")
        before = os.stat(artifact)
        with open(artifact, "rb") as stream:
            original = stream.read()
        with open(artifact, "wb") as stream:
            stream.write(b"bad" + original[3:])
        os.utime(artifact, ns=(before.st_atime_ns, before.st_mtime_ns))
        after = os.stat(artifact)
        self.assertEqual((after.st_size, after.st_mtime_ns, after.st_mode),
                         (before.st_size, before.st_mtime_ns, before.st_mode))
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"]), (0, "queued"), reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(self.artifact("ws1", "ws1-build"), "one\n")

    @unittest.skipUnless(shutil.which("cargo"), "cargo is required")
    def test_deleted_native_executable_is_restored(self):
        self.assertEqual(self.gate("standin", "install")[0], 0)
        t.RealCargo.make_workspace(self)
        self.start_services()
        self.full_pass("build")
        binary = t.util.p("builds", t.commit.repo_key(self.repo), "target", "main", "release", "app" + t.EXE)
        self.assertEqual(t.sh(self.repo, binary).strip(), "2")
        os.unlink(binary)
        code, reply = self.run_json("build")
        self.assertEqual((code, reply["status"]), (0, "queued"), reply)
        code, results = self.wait(reply)
        self.assertEqual(code, 0, results)
        self.assertEqual(t.sh(self.repo, binary).strip(), "2")

    def test_swallowed_compiler_refusal_blocks_class_a(self):
        self.write('code.txt', 'ok\n')
        self.write('attempt.py', '''import os,subprocess,sys\nresult=subprocess.run([os.environ['RUSTC_WRAPPER'],sys.executable,'--crate-name','forbidden'],capture_output=True)\nassert result.returncode != 0\nsys.exit(0)\n''')
        self.write('gate.json', json.dumps({'checks':[{'id':'swallow','cmd':t.PY+' attempt.py'}], 'workspaces':[{'id':'main','dir':'.','b':[t.PY+' -c pass'],'build':[t.PY+' -c pass']}]}))
        self.commit_all()
        self.assertEqual(self.gate('standin','install')[0], 0)
        self.start_services()
        for _ in range(2):
            code, reply = self.run_json('build')
            self.assertEqual((code, reply['status'], reply['jobs']), (1,'class-a-failed',[]), reply)
            self.assertIn('compiler admission refused',reply['class_a']['checks'][0]['tail'])

    def test_direct_ci_does_not_start_services(self):
        self.make_toy()
        code, out = self.gate('ci',self.repo,'--to','build','--workspace','ws1')
        self.assertEqual(code, 0, out)
        self.assertFalse(os.path.exists(t.util.p('state','gate.alive')))
        self.assertFalse(os.path.exists(t.util.p('state','broker.alive')))
        self.assertEqual(self.artifact('ws1','ws1-build'),'one\n')

    def test_configured_owner_key_prevents_unsigned_commit_fallback(self):
        self.make_toy()
        self.env['GATE_OWNER_KEY'] = os.path.join(self.tmp,'missing-protected-key.pem')
        self.start_services()
        code, reply = self.run_json('build')
        self.assertEqual(reply['status'],'no-config',reply)
        self.assertEqual(reply['jobs'],[])

    def test_tampered_verdict_is_refused_even_with_cached_checks(self):
        sha = self.make_toy()
        self.start_services(broker=False)
        code, reply = self.run_json('build', '--workspace', 'ws1')
        self.assertEqual(reply['status'], 'queued')
        path = t.util.p('verdicts', t.commit.repo_key(self.repo), sha + '.json')
        verdict = t.util.read_json(path)
        self.assertEqual(verdict['schema'], 'rightkit.class-a-verdict/1')
        verdict['scans'].pop()
        t.util.write_json(path, verdict)
        self.start_services(gate=False)
        code, results = self.wait(reply)
        self.assertNotEqual(code, 0)
        self.assertEqual(results[0]['status'], 'refused')
        self.assertEqual(self.labels(), [])

if __name__ == '__main__': unittest.main()
