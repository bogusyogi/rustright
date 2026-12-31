"""Partition whole journeys. Validate the plan against the Go binary on each OS."""
from collections import Counter
from pathlib import Path
import re

# Relative order of long-running journeys from Gate job 01798658489902273000-1a6c8f.
# Spread those first, then the remaining journeys and the smaller tests.
LONG = ['TestJourneyManyProjectsInOneLine', 'TestJourneyChangesInAnAppOfManyCrates',
        'TestJourneyAwkwardCrates', 'TestJourneyRunsFromAnotherTerminal',
        'TestJourneyOneMachineManyProfiles', 'TestJourneyDoctestsRunOnce',
        'TestJourneyNamedRightKitBatch', 'TestJourneyManyCratesAreLintedTogether',
        'TestJourneyNamedBinaryBatch', 'TestNamedCargoScopeCannotBorrowAFeatureSkippedWorkspaceTarget']


def inventory(folder):
    # Include a superset across GOOS. Fixture strings may also contain Go
    # declarations. The compiled -list output below is authoritative.
    names = set()
    for path in sorted(Path(folder).glob('*_test.go')):
        for name in re.findall(r'(?m)^func\s+((?:Test|Fuzz|Example)\w*)\s*\(', path.read_text(encoding='utf8')):
            if name != 'TestMain':
                names.add(name)
    if not names:
        raise ValueError('No journeys discovered')
    return names


def partition(names, index, total):
    if not 1 <= index <= total <= len(names):
        raise ValueError('Invalid shard selection')
    def rank(n):
        return (LONG.index(n) if n in LONG else len(LONG), not n.startswith('TestJourney'), n)
    return sorted(names, key=rank)[index-1::total]


def verify(names, selected, logs):
    # -list uses the actual build constraints and the same package as -run.
    listed = set(re.findall(r'(?m)^((?:Test|Example|Fuzz)\w*)\r?$', logs))
    if not listed or listed - names:
        raise ValueError(f'Empty or unplanned inventory, unknown tests {sorted(listed - names)}')
    expected = listed.intersection(selected)
    results = re.findall(r'(?m)^--- (PASS|FAIL|SKIP): (\w+) \(', logs)
    counts = Counter(name for _, name in results)
    if not expected or counts != Counter(expected):
        raise ValueError(f'Shard mismatch, missing {sorted(expected - counts.keys())}, '
                         f'extra {sorted(counts.keys() - expected)}, repeated {sorted(n for n in counts if counts[n] != 1)}')
    return dict(results_by_name={name: state for state, name in results}, eligible=len(listed))
