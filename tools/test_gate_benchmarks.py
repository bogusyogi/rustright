"""Check the scope & pairing of Theo's December observations, without rerunning builds."""
import csv
import math
import unittest
from collections import Counter, defaultdict
from pathlib import Path
from statistics import median

DATA = Path(__file__).resolve().parents[1] / "qualification-gate/src/e2e/testdata/dec30"
KEY = "experiment host repo commit tree scenario pair selectors".split()


def paired_deltas(rows, *, warm=False, isolated=False):
    """Return candidate minus control seconds. Refuse partial or mismatched samples."""
    groups = defaultdict(dict)
    for row in rows:
        key = tuple(row[field] for field in KEY)
        side = row["engine"]
        seconds = float(row["seconds"])
        if side in groups[key] or row["status"] != "pass" or not math.isfinite(seconds) or seconds <= 0:
            raise ValueError(f"invalid observation for {key}")
        groups[key][side] = (seconds, int(row["competition"]))
    values = []
    for key, pair in groups.items():
        if set(pair) != {"old", "new"}:
            raise ValueError(f"unmatched control for {key}")
        if warm and int(key[KEY.index("pair")]) == 1:
            continue
        if isolated and any(other for _, other in pair.values()):
            continue
        values.append(pair["new"][0] - pair["old"][0])
    return values


def hosted_deltas(rows):
    """Drop each runner's cold build, then pair adjacent warm runs in either order."""
    jobs = defaultdict(list)
    for row in rows:
        jobs[row["job"]].append(row)
    result = {}
    for job, runs in jobs.items():
        warm = runs[1:]
        if not warm or len(warm) % 2:
            raise ValueError("incomplete hosted comparison")
        result[job] = []
        for i in range(0, len(warm), 2):
            pair = warm[i:i + 2]
            if {r["engine"] for r in pair} != {"a", "b"}:
                raise ValueError("unmatched engines")
            if len({int(r["compilation_events"]) for r in pair}) != 1:
                raise ValueError("different compilation counts")
            times = {}
            for r in pair:
                build, overhead = float(r["elapsed_build_test"]), float(r["preflight_and_overhead"])
                if not (math.isfinite(build + overhead) and build > 0 and overhead >= 0):
                    raise ValueError("invalid hosted timing")
                times[r["engine"]] = build + overhead
            result[job].append(round(times["b"] - times["a"], 3))
    return result


class BenchmarkEvidence(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.samples = defaultdict(list)
        with (DATA / "benchmark-samples.csv").open(newline="") as f:
            for row in csv.DictReader(f):
                cls.samples[row["experiment"]].append(row)

    def test_hosted_pairs_include_preflight_and_reverse_order(self):
        path = Path(__file__).parent / "history190/benchmarks/52492616838.csv"
        with path.open(newline="") as f:
            rows = list(csv.DictReader(f))
        self.assertEqual(hosted_deltas(rows), {
            "162401877040": [5.121, -7.180],  # Three crates
            "162401877088": [0.565, -0.428],  # Two crates
        })
        for change in [dict(job="other"), dict(engine="a"), dict(compilation_events="105"),
                       dict(preflight_and_overhead="nan")]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                hosted_deltas([*rows[:2], {**rows[2], **change}, *rows[3:]])

    def test_installed_comparison_only_exercises_single_selectors(self):
        rows = self.samples["installed40"]
        self.assertEqual(Counter(r["selectors"] for r in rows), {"1": 284})
        self.assertEqual(len({r["repo"] for r in rows}), 11)
        self.assertFalse(any(r["repo"].lower() == "rightkit" for r in rows))
        for host, count, delta in [("Mac", 94, -0.015), ("Dell", 48, 0.129)]:
            times = paired_deltas(r for r in rows if r["host"] == host)
            self.assertEqual(len(times), count)
            self.assertAlmostEqual(median(times), delta, places=3)

    def test_warm_repeats_exclude_first_pair(self):
        rows = self.samples["repaired53"]
        self.assertEqual({(r["repo"], r["selectors"]) for r in rows}, {("rightkit", "3")})
        all_pairs = paired_deltas(rows, isolated=True)
        warm = paired_deltas(rows, warm=True, isolated=True)
        self.assertEqual((len(all_pairs), len(warm)), (5, 4))
        self.assertAlmostEqual(median(all_pairs), 1.740, places=3)
        self.assertAlmostEqual(median(warm), 1.846, places=3)

    def test_thirty_crates_lack_control(self):
        row, = self.samples["large53"]
        self.assertEqual((row["engine"], row["selectors"], row["competition"]), ("new", "30", "2"))
        with self.assertRaisesRegex(ValueError, "unmatched control"):
            paired_deltas([row], isolated=True)

    def test_invalid_pairs_cannot_establish_savings(self):
        a, b = self.samples["repaired53"][:2]
        for change in [dict(status="fail"), dict(tree="other"), dict(selectors="1"),
                       dict(engine=a["engine"]), dict(seconds="nan"), dict(host="other")]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                paired_deltas([a, {**b, **change}])
        self.assertEqual(paired_deltas([a, {**b, "competition": "1"}], isolated=True), [])


if __name__ == "__main__":
    unittest.main()
