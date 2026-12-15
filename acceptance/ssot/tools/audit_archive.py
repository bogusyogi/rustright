"""Verify the catalogue against the exact historical Git blobs from RustRight Archive."""
import argparse
from collections import Counter
import csv
import hashlib
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile

from packlib import digest, read_json
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'catalogue'))
from extract_historical_episodes import extract

SSOT = 'e7e87f35dd75f991b495caa1420407f3c96ee189'
ANNEX = 'e305605fa8f4ddea050c3a5edf605187e13e426a'
DOCS = 'docs/audits/loop-2026-11-10/'
ANNEX_SHA256 = '32d727af72c058777d236adf03df1b79ef8967b68a18f165eeb33c49f886eb67'


def check(archive):
    cat = read_json(ROOT / 'catalogue/requirements.json')
    files = cat['metadata']['source_files']
    for name, measured in files.items():
        if digest(ROOT.parent / 'original-source' / name) != measured:
            raise ValueError('Changed original matrix ' + name)

    def blob(commit, name):
        return subprocess.check_output(['git', '-C', archive, 'show', commit + ':' + DOCS + name])

    ssot = blob(SSOT, 'SSOT.md')
    csv_bytes = blob(ANNEX, 'ssot-data/regressions.csv')
    if hashlib.sha256(csv_bytes).hexdigest() != ANNEX_SHA256:
        raise ValueError('Annex changed')
    # Four standalone CR characters would shift later GitHub links with universal newline conversion.
    lines = ssot.decode('utf-8').split('\n')
    annex = {row['id']: row for row in csv.DictReader(io.StringIO(csv_bytes.decode('utf-8-sig'), newline=''))}
    counts = Counter()
    for record in cat['records']:
        key, ref = record['id'], record['provenance']
        if record['namespace'] == 'L':
            number = ref['lf_line']
            line = lines[number - 1]
            if (ref['commit'] != SSOT or ref['blob_sha'] != 'f2ec4d0cbdc241b3a6b636e9695702cb74f10cb1'
                    or record['original_text'] not in line or key not in line
                    or not ref['url'].endswith('#L' + str(number))):
                raise ValueError('Numbered record mismatch ' + key)
            counts['numbered'] += 1
        else:
            if ref['source_commit'] != ANNEX or annex[key]['row_text_verbatim'] != record['original_text']:
                raise ValueError('Annex record mismatch ' + key)
            counts['annex'] += 1
    with tempfile.TemporaryDirectory() as tmp:
        source = Path(tmp) / 'SSOT.md'
        source.write_bytes(ssot)
        episodes = extract(source)
    if episodes != cat['historical_run_episodes']:
        raise ValueError('Historical run table mismatch')
    baseline = read_json(ROOT / 'catalogue/checkpoint.json')
    if len(baseline['cases']) != 353 or set(baseline['cases']) - {c['id'] for c in cat['cases']}:
        raise ValueError('Missing original control')
    if counts != {'numbered': 215, 'annex': 77}:
        raise ValueError('Incomplete source inventory')
    return dict(archive='bogusyogi/rustright-archive', ssot_commit=SSOT, annex_commit=ANNEX,
                ssot_sha256=hashlib.sha256(ssot).hexdigest(), annex_sha256=ANNEX_SHA256,
                original_source_files=files, matched=counts, preserved_original_cases=len(baseline['cases']),
                historical_rows=episodes.get('row_count',len(episodes.get('episodes',[]))),
                scope='Historical source and control retention only', status='pass')


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('archive', type=Path, help='RustRight Archive checkout containing both historical objects')
    print(json.dumps(check(p.parse_args().archive), indent=2))
