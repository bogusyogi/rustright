import copy
import unittest
from hosted import SYSTEMS, validate


class HostedTests(unittest.TestCase):
    def setUp(self):
        self.jobs, self.reports = {}, {}
        for system, n in SYSTEMS.items():
            for i in range(n + 1):
                lane = f'{i}/{n}' if i else 'unit'
                self.jobs[f'Qualify ({system}-latest, {lane})'] = 'success'
                self.reports[f'qualification-{system}-latest-{lane.replace("/", "-")}'] = dict(
                    lane=lane, revision='sha', tree='tree', wall_s=12, eligible=n,
                    results_by_name={f'Test{i}': 'PASS'})

    def test_complete_and_unambiguous(self):
        validate('sha', 'tree', self.jobs, self.reports)
        key = 'qualification-windows-latest-1-4'
        for change in (dict(revision='wrong'), dict(tree='wrong'), dict(lane='wrong'), dict(wall_s=600),
                       dict(eligible=5), dict(results_by_name={}), dict(results_by_name={'Test2': 'PASS'}),
                       dict(results_by_name={'Test1': 'SKIP'}), dict(results_by_name={'Test1': 'FAIL'})):
            with self.subTest(change=change), self.assertRaises(ValueError):
                reports = copy.deepcopy(self.reports)
                reports[key].update(change)
                validate('sha', 'tree', self.jobs, reports)
        with self.assertRaises(ValueError):
            validate('sha', 'tree', {}, self.reports)
        self.reports.pop(key)
        with self.assertRaises(ValueError):
            validate('sha', 'tree', self.jobs, self.reports)


if __name__ == '__main__':
    unittest.main()
