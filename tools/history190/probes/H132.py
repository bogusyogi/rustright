import csv
from pathlib import Path

path = Path('qualification-gate/src/e2e/testdata/failures.csv')
if not path.is_file():
    print('H132: failure catalogue is missing')
    raise SystemExit(1)
rows = list(csv.DictReader(path.open(encoding='utf-8')))
bad = [r['id'] for r in rows if r.get('owner') == 'gate' and (not r.get('tests', '').strip() or 'TestSSOT' in r.get('tests', ''))]
if bad:
    print('H132: gate rows retain stale function-only witnesses: ' + ','.join(bad[:8]))
    raise SystemExit(1)
