#!/usr/bin/env python3
"""Regenerate the offline map, source matrix and one-row-per-control audit."""
import argparse
from collections import Counter
import csv
import json
from pathlib import Path
import shutil
import subprocess
import sys

from packlib import read_json, result_errors, suite_digest
from verify_pack import catalogue_errors, implementation_errors, lock_errors

ROOT = Path(__file__).resolve().parents[1]


def join(values):
    return ' | '.join(dict.fromkeys(str(v) for v in values if v))


def describe(c):
    imp = c['implementation']
    where = (imp.get('file', '') + '#' + imp.get('function', '')).strip('#')
    return c['id'] + ':' + imp['status'] + (':' + where if where else '')


def counts(statuses):
    data = Counter(statuses)
    return ', '.join(f'{key} {data[key]}' for key in ('pass', 'fail', 'blocked', 'not_run') if data[key])


def write_csv(path, rows):
    with path.open('w', encoding='utf-8', newline='') as target:
        writer = csv.DictWriter(target, fieldnames=list(rows[0]), lineterminator='\n')
        writer.writeheader()
        for row in rows:
            def cell(value):
                if not isinstance(value, str):
                    return value
                # Flatten multi-line diagnostics for spreadsheets and keep formula-looking cells literal.
                value = ' '.join(line.strip() for line in value.splitlines()).strip()
                return "'" + value if value[:1] in ('+', '=', '@', '-') else value
            writer.writerow({k: cell(v) for k,v in row.items()})


def render(out, report_path=None):
    cat_path = ROOT / 'catalogue/requirements.json'
    cat = read_json(cat_path)
    errors = catalogue_errors(cat) + implementation_errors(ROOT, cat) + lock_errors(ROOT, cat)
    cases = {c['id']: c for c in cat['cases']}
    report = read_json(report_path) if report_path else {}
    if report_path:
        if report.get('scope') != 'coordinated-acceptance':
            raise ValueError('Use one complete coordinator report for all exports')
        errors.extend(result_errors(report, cat, suite_digest(ROOT), report_path.parent))
    if errors:
        raise ValueError(errors[:10])
    rows = {r['case_id']: r for r in report.get('results', [])}
    candidate = report.get('candidate', {}).get('commit', '')
    host = '/'.join(report.get('platform', {}).get(k, '') for k in ('os', 'arch')) if report else ''
    suite = suite_digest(ROOT)
    profile = report.get('candidate', {}).get('distribution', {}).get('profile', '')
    linux_pass = profile == 'linux-loop' and report.get('status') == 'pass' and host.startswith('linux/')
    label = 'Linux loop passed · release unqualified' if linux_pass else 'Unqualified'
    def status(c):
        return rows.get(c['id'], {}).get('status', 'not_run')

    out.mkdir(exist_ok=True, parents=True)
    details = out / 'ssot'
    details.mkdir(exist_ok=True)
    matrix, gaps, audit = [], [], []
    for record in cat['records']:
        related = [cases[i] for i in record['case_ids']]
        pos, neg = ([c for c in related if c['polarity'] == pol] for pol in ('positive','negative'))
        src = record['provenance']
        remaining = [c['id'] for c in related if c.get('required_for_current_delivery',True) and status(c) != 'pass']
        matrix.append(dict(
            SSOT_ID=record['id'], Historical_Failure=record['title'], Disposition=record['disposition'],
            Execution_Scope=('Gate runtime' if record.get('gate_runtime_obligation') else
                             {'evidence':'Evidence verification', 'superseded_mechanism':'Retired mechanism'}
                             .get(record['disposition'], 'Documentary or outside gate runtime')),
            Requirement=record['required_behavior'], Journey_Families=join(sorted({c['family_id'] for c in related})),
            Behavior_Groups=join(record['group_ids']), Positive_Test_IDs=join(c['id'] for c in pos),
            Positive_Implementation=join(describe(c) for c in pos), Negative_Test_IDs=join(c['id'] for c in neg),
            Negative_Implementation=join(describe(c) for c in neg),
            Latest_Qualification=label + (' · ' + host + ' · ' + counts(status(c) for c in related) if report else ' · no run embedded'),
            Remaining_Proof=join([record.get('historical_closure_note'), *remaining]) or 'See platform and application qualification requirements',
            Source_Commit=src['commit'], Source_URL=src['url'], Candidate_Commit=candidate, Suite_SHA256=suite,
            Positive_Observations=counts(status(c) for c in pos),Negative_Observations=counts(status(c) for c in neg)))
    for group in cat['groups']:
        related = [c for c in cases.values() if c['group_id'] == group['id']]
        bound = [c for c in related if c['implementation']['status'] == 'implemented']
        mandatory = [c for c in related if c.get('required_for_current_delivery',True)]
        gaps.append(dict(group_id=group['id'],title=group['title'],source_records=len(group['record_ids']),
                         designed_controls=len(related),implemented_checkpoints=len(bound),
                         current_required_implemented=sum(c in bound for c in mandatory),fully_qualified='No',
                         unbound_required=join(c['id'] for c in mandatory if c not in bound),
                         derived_controls=sum('assertion_ids' in c for c in related),observations=counts(map(status, related))))
    for c in cases.values():
        imp = c['implementation']
        row = rows.get(c['id'], {})
        observed = row.get('observed','')
        audit.append(dict(control=c['id'],group=c['group_id'],family=c['family_id'],polarity=c['polarity'],title=c['title'],
                          original_binding=c.get('checkpoint_status','added'),binding=imp['status'],
                          source=imp.get('file',''),function=imp.get('function',''),source_test=imp.get('test_source',''),
                          derived_from=join(c.get('assertion_ids',[])),
                          also_requires=join(cases[c['paired_case_id']].get('assertion_ids',[])) if
                              c.get('assertion_ids') and c['polarity']=='negative' and c.get('paired_case_id') else '',
                          platform_prerequisites=json.dumps(c.get('host_assertion_ids',{}),sort_keys=True),
                          execution_kind=c['execution_kind'],
                          required=c.get('required_for_current_delivery',True),platforms=join(c['platforms']),
                          records=join(c['record_ids']),candidate=candidate,host=host,status=status(c),
                          observation=(observed if isinstance(observed,str) else json.dumps(observed,ensure_ascii=False))[:2400],
                          evidence_report=row.get('origin_report',''),evidence_files=len(row.get('evidence',[])),
                          scope=c.get('qualification_limit',''),suite_sha256=suite))
    write_csv(out / 'Error-to-E2E-Test-Matrix.csv', matrix)
    write_csv(details / 'Coverage-Gaps.csv', gaps)
    write_csv(details / 'Control-Status.csv', audit)
    dest = out / 'SSOT-Failure-to-E2E-Tracker.html'
    subprocess.run([sys.executable, ROOT/'tools/build_tracker.py','--catalogue',cat_path,
                    '--apps',ROOT/'apps-baseline.json','--out',dest,
                    *(['--results',report_path] if report_path else [])],check=True)
    shutil.copyfile(dest,details/'SSOT-Acceptance-Tracker.html')
    print(json.dumps(dict(matrix=len(matrix),groups=len(gaps),controls=len(audit),candidate=candidate,host=host)))


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--out',type=Path,default=ROOT.parent)
    p.add_argument('--results',type=Path)
    args = p.parse_args()
    render(args.out.resolve(),args.results.resolve() if args.results else None)
