import copy
import unittest
from hosted import SYSTEMS, TARGETS, validate


class HostedTests(unittest.TestCase):
    def setUp(self):
        self.jobs, self.reports = {}, {}
        self.bundles = {t: 'digest-' + t for t in TARGETS}
        self.jobs = {f'Build ({t})': 'success' for t in TARGETS}
        self.jobs['Attest qualified Gate'] = 'success'
        for system, n in SYSTEMS.items():
            target = {'ubuntu': 'linux-x86_64', 'macos': 'macos-arm64', 'windows': 'windows-x86_64'}[system]
            for i in range(n + 1):
                lane = f'{i}/{n}' if i else 'unit'
                self.jobs[f'Qualify ({system}-latest, {lane})'] = 'success'
                self.reports[f'qualification-{system}-latest-{lane.replace("/", "-")}'] = dict(
                    run='7', attempt='1', target=target, bundle=self.bundles[target], version='v', passed=1,
                    lane=lane, revision='sha', tree='tree', wall_s=12, eligible=n,
                    results_by_name={f'Test{i}': 'PASS'})

    def test_complete_and_unambiguous(self):
        validate('sha', 'tree', self.jobs, self.reports, 7, self.bundles, 'v')
        key = 'qualification-windows-latest-1-4'
        for change in (dict(revision='wrong'), dict(tree='wrong'), dict(lane='wrong'), dict(wall_s=600),
                       dict(run='8'), dict(attempt='2'), dict(bundle='stale'), dict(target='macos-arm64'),
                       dict(version='wrong'), dict(eligible=5), dict(results_by_name={}), dict(results_by_name={'Test2': 'PASS'}),
                       dict(results_by_name={'Test1': 'SKIP'}), dict(results_by_name={'Test1': 'FAIL'})):
            with self.subTest(change=change), self.assertRaises(ValueError):
                reports = copy.deepcopy(self.reports)
                reports[key].update(change)
                validate('sha', 'tree', self.jobs, reports, 7, self.bundles, 'v')
        with self.assertRaises(ValueError):
            validate('sha', 'tree', {}, self.reports, 7, self.bundles, 'v')
        self.reports.pop(key)
        with self.assertRaises(ValueError):
            validate('sha', 'tree', self.jobs, self.reports, 7, self.bundles, 'v')


if __name__ == '__main__':
    unittest.main()
