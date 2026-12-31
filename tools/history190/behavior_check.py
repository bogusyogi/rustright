"""Verify the behavioral supplement independently of the frozen source contracts."""
import argparse
import csv
import hashlib
import json
from sensitivity import REVISION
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


def validate_controls(cases):
    mutations = json.loads((FOLDER / 'mutations.json').read_text(encoding='utf-8'))
    controls = {c['id']: c for c in cases if c['classification'] == 'parent-pass'}
    require(len(controls) == 10 and controls.keys() == mutations.keys(), 'control coverage')
    expected = {(k, h) for k, c in controls.items() for h in ('Mac', 'Dell') if c[h]}
    jobs = set()
    for r in rows(FOLDER / 'sensitivity.csv'):
        key, host = r['id'], r['host']
        require((key, host) in expected, 'unexpected mutation receipt')
        expected.remove((key, host))
        probe = probe_file(FOLDER, controls[key], 'current')
        fault = json.dumps(mutations[key], sort_keys=True).encode()
        require(r['probe'] == hashlib.sha256(probe.read_bytes()).hexdigest()
                and r['mutation'] == hashlib.sha256(fault).hexdigest()
                and r['revision'] == REVISION and r['state'] == 'detected'
                and r['job'] and r['job'] not in jobs, key + ' sensitivity provenance')
        jobs.add(r['job'])
    require(not expected, 'missing mutation receipts')
    folder = FOLDER / 'rightkit'
    digest = hashlib.sha256((folder / 'successor.py').read_bytes()).hexdigest()
    hosts = {'Mac': '5b4f30457d88b8beb8a88b79200709c9159e52de',
             'Dell': '975002ddf91b6d6410985560b42692afc7ad2bf7'}
    for r in rows(folder / 'successor.csv'):
        require(r['case'] == 'H125a' and r['revision'] == hosts.pop(r['host'], None)
                and r['probe'] == digest and r['empty'] == r['ignored'] == 'pass'
                and r['tracked'] == 'rejected', 'RightKit successor preflight')
    require(not hosts, 'missing RightKit successor host')


def validate():
    original = {r['id'] for r in rows(HERE / 'probes/cases.csv') if r['mode'] == 'python'}
    cases = rows(FOLDER / 'cases.csv')
    require(len(original) == 133 and len(cases) == 133 and {c['id'] for c in cases} == original,
            'behavioral supplement must account for the original 133 exactly once')
    require(sum(c['classification'] == 'reproduced' for c in cases) == 122, 'reproduction count')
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
            require(key == 'H125a' and c['reason'], key + ' missing external evidence')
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
    validate_controls(cases)
    return cases


def stage(cases, clean):
    for c in cases:
        if c['mode'] != 'go' or c['platform'] not in ('any',sys.platform):
            continue
        path = probe_file(FOLDER,c,'current')
        # Current adapters keep the historical inputs & digests immutable.
        if c['id'] in {'H030', 'H031', 'H072', 'H076b'}:
            path = HERE / 'current' / (c['id'] + '.go.txt')
        if c['id'] == 'H154' and sys.platform == 'win32':
            path = HERE / 'current' / 'H154.windows.go.txt'
        content = path.read_bytes()
        if c['id'] == 'H188a':
            # The Windows native Path witness intentionally replaces the
            # process path. Let testing restore it before the next witness.
            marker = b'_ = os.Unsetenv("PATH")'
            require(content.count(marker) == 1, 'H188a lost its environment reset')
            content = content.replace(marker, b't.Setenv("PATH", os.Getenv("PATH"))\n\t' + marker)
        if c['id'] == 'H152':
            # Gate stores canonical directories. A hosted Windows temporary
            # directory may use its 8.3 alias. Match the same directory and
            # the exact process, including the second request for D.
            old = b"""	aa, _ := filepath.Abs(a)
	bb, _ := filepath.Abs(b)
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))"""
            new = b"""	aa, errA := os.Stat(a)
	bb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(aa, bb)"""
            require(content.count(old) == 1 and content.count(b'waitAsked(peers[') == 4,
                    'H152 no longer contains the Windows queue observer')
            content = content.replace(old, new).replace(
                b'waitAsked := func(dir string)', b'waitAsked := func(dir string, cmd *exec.Cmd)').replace(
                b'if same152(folder, dir) {', b'if rec["pid"] == float64(cmd.Process.Pid) && same152(folder, dir) {')
            for peer in ['B', 'C', 'D']:
                content = content.replace(f'waitAsked(peers["{peer}"])'.encode(),
                                          f'waitAsked(peers["{peer}"], {peer.lower()}cmd)'.encode())
        if c['id'] == 'H074':
            # This witness simulates the LOCAL queue. Hosted jobs finish
            # independent work by design. Both paths run in journey_queue.
            marker = b'j := newJourney(t)'
            require(content.count(marker) == 1, 'H074 lost its local fixture')
            content = content.replace(marker, marker + b'\n\tj.env["GITHUB_ACTIONS"] = "false"')
        package = re.search(r'(?m)^package (\w+)', path.read_text(encoding='utf-8'))[1]
        folder = {'main':'.','discover':'internal/discover','e2e_test':'e2e'}[package]
        dest = ROOT / MODULE / folder / ('behavior_' + c['id'].lower() + '_test.go')
        if clean:
            if dest.exists():
                require(dest.read_bytes() == content, 'refusing to remove changed ' + str(dest))
                dest.unlink()
        else:
            with dest.open('xb') as stream:
                stream.write(content)


if __name__ == '__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    mode=parser.add_mutually_exclusive_group()
    mode.add_argument('--stage',action='store_true')
    mode.add_argument('--clean',action='store_true')
    args=parser.parse_args()
    cases=validate()
    if args.stage or args.clean:
        stage(cases,args.clean)
    print('Behavioral supplement',len(cases),'rows,','122 reproduced in Gate, 10 mutation controls, 1 external RightKit replay & successor')
