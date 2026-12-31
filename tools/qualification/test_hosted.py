import copy
import io
import tarfile
import zipfile
import unittest
import tempfile
from pathlib import Path
from hosted import SYSTEMS, TARGETS, validate
from release_evidence import sha, verify_archive


class HostedTests(unittest.TestCase):
    def setUp(self):
        self.jobs, self.reports = {}, {}
        self.bundles = {t: 'digest-' + t for t in TARGETS}
        self.products = {t: 'product-' + t for t in TARGETS}
        self.jobs = {f'Build ({t})': 'success' for t in TARGETS}
        self.jobs['Attest qualified Gate'] = 'success'
        for system, n in SYSTEMS.items():
            target = {'ubuntu': 'linux-x86_64', 'macos': 'macos-arm64', 'windows': 'windows-x86_64'}[system]
            for i in range(n + 1):
                lane = f'{i}/{n}' if i else 'unit'
                self.jobs[f'Qualify ({system}-latest, {lane})'] = 'success'
                self.reports[f'qualification-{system}-latest-{lane.replace("/", "-")}'] = dict(
                    run='7', attempt='1', target=target, product=self.products[target], bundle=self.bundles[target], version='v', passed=1,
                    lane=lane, revision='sha', tree='tree', wall_s=12, eligible=n,
                    results_by_name={f'Test{i}': 'PASS'})

    def test_archive_must_contain_the_signing_output(self):
        data = b'signed Gate'
        for target in TARGETS:
            stream = io.BytesIO()
            if target.startswith('windows'):
                with zipfile.ZipFile(stream, 'w') as z:
                    z.writestr('./bin/', b'')
                    z.writestr('./bin/gate.exe', data)
            else:
                with tarfile.open(fileobj=stream, mode='w:gz') as tar:
                    directory = tarfile.TarInfo('bin/')
                    directory.type = tarfile.DIRTYPE
                    tar.addfile(directory)
                    program = tarfile.TarInfo('bin/gate')
                    program.size = len(data)
                    tar.addfile(program, io.BytesIO(data))
            with tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / 'archive'
                path.write_bytes(stream.getvalue())
                verify_archive(path, target, sha(data))
                with self.assertRaises(RuntimeError):
                    verify_archive(path, target, sha(b'other product'))

    def test_complete_and_unambiguous(self):
        validate('sha', 'tree', self.jobs, self.reports, 7, self.bundles, 'v', self.products)
        key = 'qualification-windows-latest-1-4'
        for change in (dict(revision='wrong'), dict(tree='wrong'), dict(lane='wrong'), dict(wall_s=600),
                       dict(product='wrong'), dict(run='8'), dict(attempt='2'), dict(bundle='stale'), dict(target='macos-arm64'),
                       dict(version='wrong'), dict(eligible=5), dict(results_by_name={}), dict(results_by_name={'Test2': 'PASS'}),
                       dict(results_by_name={'Test1': 'SKIP'}), dict(results_by_name={'Test1': 'FAIL'})):
            with self.subTest(change=change), self.assertRaises(ValueError):
                reports = copy.deepcopy(self.reports)
                reports[key].update(change)
                validate('sha', 'tree', self.jobs, reports, 7, self.bundles, 'v', self.products)
        with self.assertRaises(ValueError):
            validate('sha', 'tree', {}, self.reports, 7, self.bundles, 'v', self.products)
        self.reports.pop(key)
        with self.assertRaises(ValueError):
            validate('sha', 'tree', self.jobs, self.reports, 7, self.bundles, 'v', self.products)


if __name__ == '__main__':
    unittest.main()
