"""Verify the behavioral supplement independently of the frozen source contracts."""
import argparse
import csv
import hashlib
from pathlib import Path
import re
import sys

from behavior.rightkit.run import REVISIONS
from replay import HERE, MODULE, probe_file

FOLDER = HERE / 'behavior'
ROOT = HERE.parents[1]


def rows(path):
    with path.open(encoding='utf-8-sig', newline='') as stream:
        return list(csv.DictReader(stream))


def require(condition, message):
    if not condition:
        raise ValueError(message)


def validate_rightkit():
    # The retired preflight cannot contribute a current RustRight pass.
    folder = FOLDER / 'rightkit'
    digest = hashlib.sha256((folder / 'H125a.py').read_bytes()).hexdigest()
    expected = {(host, role) for host in ('Mac', 'Dell') for role in REVISIONS}
    for record in rows(folder / 'evidence.csv'):
        key = record['host'], record['role']
        require(key in expected, 'unexpected RightKit observation')
        expected.remove(key)
        require(record['id'] == 'H125a' and record['repo'] == 'RightKit'
                and record['revision'] == REVISIONS[record['role']]
                and record['probe'] == digest, 'H125a provenance')
        require(record['empty'] == 'ok' and record['tracked'] == 'fail'
                and record['ignored'] == ('fail' if record['role'] == 'broken' else 'ok'),
                'H125a preflight controls')
    require(not expected, 'missing RightKit observation')


def validate():
    original = {r['id'] for r in rows(HERE / 'probes/cases.csv') if r['mode'] == 'python'}
    cases = rows(FOLDER / 'cases.csv')
    require(len(original) == 133 and len(cases) == 133 and {c['id'] for c in cases} == original,
            'behavioral supplement must account for the original 133 exactly once')
    evidence = rows(FOLDER / 'evidence.csv')
    actual = {(r['id'], r['host'], r['role']): r for r in evidence}
    require(len(actual) == len(evidence), 'duplicate observation')
    for c in cases:
        key = c['id']
        require(c['platform'] in ('any','win32','darwin','linux'), key)
        category = c['classification']
        require(category in ('reproduced', 'parent-pass', 'unresolved'), key + ' invalid classification')
        require((category == 'unresolved') == (c['mode'] == 'unresolved'), key + ' inconsistent status')
        if c['mode'] == 'unresolved':
            require(c['reason'], key + ' missing blocker')
            continue
        for host, platform in [('Mac','darwin'), ('Dell','win32')]:
            if c['platform'] not in ('any',platform):
                continue
            for role in ('broken','fixed','current'):
                record = actual.pop((key,host,role), None)
                probe = probe_file(FOLDER,c,role)
                require(record and record['revision'] == c[host if role == 'current' else role], f'{key} {host} {role} revision')
                require(record['probe'] == hashlib.sha256(probe.read_bytes()).hexdigest(), key + ' changed')
                expected = 'miss' if category == 'parent-pass' else 'caught'
                require(record['state'] == (expected if role == 'broken' else 'pass'), key + ' failed')
                if c['mode'] in ('go','journey'):
                    require(record['job'], key + ' lacks Gate job')
    require(not actual, 'unexpected evidence')
    validate_rightkit()
    return cases


def stage(cases, clean):
    for c in cases:
        if c['mode'] != 'go' or c['platform'] not in ('any',sys.platform):
            continue
        path = probe_file(FOLDER,c,'current')
        package = re.search(r'(?m)^package (\w+)', path.read_text(encoding='utf-8'))[1]
        folder = {'main':'.','discover':'internal/discover','e2e_test':'e2e'}[package]
        dest = ROOT / MODULE / folder / ('behavior_' + c['id'].lower() + '_test.go')
        if clean:
            if dest.exists():
                require(dest.read_bytes() == path.read_bytes(), 'refusing to remove changed ' + str(dest))
                dest.unlink()
        else:
            with dest.open('xb') as stream:
                stream.write(path.read_bytes())


if __name__ == '__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    mode=parser.add_mutually_exclusive_group()
    mode.add_argument('--stage',action='store_true')
    mode.add_argument('--clean',action='store_true')
    args=parser.parse_args()
    cases=validate()
    if args.stage or args.clean:
        stage(cases,args.clean)
    print('Behavioral supplement',len(cases),'rows,',sum(c['mode']=='unresolved' for c in cases),'unresolved')
