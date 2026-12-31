"""Checks for the replay driver. No build tool is invoked by these tests."""
import contextlib
import io
import json
import os
import sys
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import patch

import replay


class ReplayTests(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)

    def test_full_journeys_keep_siblings_and_separate_parents(self):
        groups = []

        def run(repo, out, sha, role, group, full):
            self.assertTrue(full)
            groups.append({c['id'] for c, path in group})
            return ['pass'] * len(group)

        argv = ['replay.py', '--out', str(self.root), '--full-journeys',
                '--roles', 'current', '--only', 'H339', 'H340', 'H341', 'H342']
        with patch('sys.argv', argv), patch.object(replay, 'git', return_value='abc'), \
                patch.object(replay, 'run_group', side_effect=run):
            self.assertEqual(replay.main(), 0)
        self.assertCountEqual(groups, [{'H339', 'H341', 'H342'}, {'H340'}])

    def test_revisions_of_one_crate_never_overlap(self):
        running = threading.Lock()
        roles = []

        def run(repo, out, sha, role, group, full):
            self.assertTrue(running.acquire(blocking=False), 'concurrent use of the same crate')
            try:
                roles.append(role)
                # Release the GIL so another worker can attempt to enter.
                threading.Event().wait(0.05)
            finally:
                running.release()
            return ['caught' if role == 'broken' else 'pass']

        argv = ['replay.py', '--out', str(self.root), '--full-journeys', '--only', 'H339']
        with patch('sys.argv', argv), patch.object(replay, 'git', return_value='abc'), \
                patch.object(replay, 'run_group', side_effect=run):
            self.assertEqual(replay.main(), 0)
        self.assertCountEqual(roles, ['broken', 'fixed', 'current'])

    def test_gate_helpers_have_private_temp_directories(self):
        def inspect(args, folder, timeout, env):
            tmp = Path(env['TMPDIR'])
            self.assertEqual(str(tmp), env['TEMP'])
            self.assertEqual(str(tmp), env['TMP'])
            self.assertTrue(tmp.is_dir())
            (tmp / 'gate-e2e-bins-1').mkdir()
            return tmp

        with patch.object(replay, 'invoke', side_effect=inspect):
            one = replay.command(['gate', 'build'], self.root, 1)
            two = replay.command(['gate', 'build'], self.root, 1)
        self.assertNotEqual(one, two)
        self.assertFalse(one.exists())
        self.assertFalse(two.exists())

    def test_probe_cannot_write_to_the_live_home(self):
        live = self.root / 'primary'
        script = self.root / 'probe.py'
        script.write_text("import os, pathlib\np=pathlib.Path(os.environ['GATE_HOME'])\np.mkdir(exist_ok=True)\n(p/'ledger').write_text('probe')\nprint(p)\n")
        with patch.dict(os.environ, GATE_HOME=str(live)):
            code, output = replay.command([sys.executable, str(script)], self.root, 15)
            self.assertEqual(code, 0, output)
            self.assertFalse(live.exists(), 'synthetic row written to production')
            self.assertFalse(Path(output.strip()).exists(), 'temporary home was left behind')
            self.assertEqual(os.environ['GATE_HOME'], str(live))

    def test_failed_build_log_survives_private_home_cleanup(self):
        def fake_build(args, folder, timeout, env):
            home = Path(env['GATE_HOME'])
            self.assertNotEqual(home, self.root)
            log = home / 'jobs' / 'job-17' / 'test.log'
            log.parent.mkdir(parents=True)
            log.write_text('--- FAIL: TestRegression (0.02s)\n')
            return 1, 'qualification-gate-src test:1 runs, log ' + str(log) + '\n'
        with patch.dict(os.environ, GATE_HOME=str(self.root)), patch.object(replay, 'invoke', side_effect=fake_build):
            code, output, job, log = replay.run_build(['gate', 'build'], self.root, 50)
        self.assertEqual((code, job, log), (1, 'job-17', '--- FAIL: TestRegression (0.02s)\n'))
        self.assertFalse(Path(output.split('log ')[1].strip()).exists())

    def test_timeout_or_wrong_failure_cannot_count_as_red(self):
        path = self.root / 'H074.go.txt'
        path.write_text('package e2e_test')
        group = [({'id': 'H074', 'mode': 'go'}, path)]
        failure = '    history_h074_test.go:12: H074: delayed\n--- FAIL: TestH074 (1s)\n'
        for log, expected in [(failure, 'caught'), (failure + 'panic: test timed out', 'error'),
                              (failure.replace('H074:', 'fixture:'), 'error')]:
            with patch.object(replay, 'BASE', self.root), patch.object(replay, 'export'), \
                    patch.object(replay, 'gate', return_value=(1, '', 'job', log)), \
                    contextlib.redirect_stdout(io.StringIO()):
                result = replay.run_group(self.root, self.root, 'abc', 'broken', group)
            self.assertEqual(result, [expected])
            self.assertEqual(json.loads((self.root / 'H074-broken.json').read_text())['state'], expected)


if __name__ == '__main__':
    unittest.main()
