import tempfile
import unittest
from pathlib import Path
from shard import inventory, partition, verify


class ShardTests(unittest.TestCase):
    def test_each_journey_is_scheduled_once(self):
        with tempfile.TemporaryDirectory() as d:
            path = Path(d) / 'fixture_test.go'
            paths = ['TestMain', 'TestWindows', 'TestA', 'TestB', 'TestJourneyAwkwardCrates', 'TestHistory123']
            path.write_text(''.join(f'func {n}(other *testing.T) {{}}\n' for n in paths))
            names = inventory(d)
            self.assertCountEqual(paths[1:], names)
            for count in range(1, 5):
                self.assertCountEqual(paths[1:], [n for i in range(1, count+1) for n in partition(names, i, count)])
            (Path(d) / 'duplicate_test.go').write_bytes(path.read_bytes())
            self.assertEqual(inventory(d), names)

    def test_reconcile_actual_platform_build(self):
        names = {'TestA', 'TestB', 'TestWindows'}
        logs = 'TestA\nTestB\n--- PASS: TestA (1.00s)\n    --- PASS: TestA/sub (0.50s)\n'
        self.assertEqual(verify(names, ['TestA', 'TestWindows'], logs)['eligible'], 2)
        for selected, altered in [(['TestA'], ''), (['TestB'], logs), (names, logs),
                                  (['TestA'], logs + logs), (['TestA'], logs + 'TestNew\n')]:
            with self.assertRaises(ValueError):
                verify(names, selected, altered)


if __name__ == '__main__':
    unittest.main()
