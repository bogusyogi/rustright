#!/usr/bin/env python3
"""Run a pinned consumer checkout. Never silently update it to the gate under test."""
import argparse
from datetime import datetime, timezone
import importlib
import json
from pathlib import Path
import platform
import sys
import traceback

from consumer_support import Journey, Blocked
from registry import case_definitions

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'tools'))
from packlib import digest, suite_digest, SCHEMA

PIN = 'a8547f5adf51b4a3dfbe0a454de8d2a4935ad4e6'
MODULES = {'source': __name__, 'desktop': 'desktop', 'installed': 'installed', 'receipts': 'receipt_checks', 'go_product': 'go_product', 'capabilities': 'capabilities', 'generation': 'generation', 'real_steps': 'generation',
           'seam': 'generation', 'order': 'order', 'packaged_app': 'packaged_app', 'packaged': 'packaged', 'workflow': 'workflow',
           'verifier': 'workflow', 'toolchain': 'workflow'}


def journey_source(r):
    if not r.root or not (r.root / '.git').exists():
        raise Blocked('Supply --rightkit pointing to the pinned Git checkout')
    head = r.run(['git', 'rev-parse', 'HEAD'])
    status = r.run(['git', 'status', '--porcelain'])
    match = not head.returncode and not status.returncode and head.stdout.strip() == r.pin and not status.stdout
    r.check('RK-SOURCE-P', match, f'Expected {r.pin}, found {head.stdout.strip()}, changes {status.stdout}')
    if not match:
        raise Blocked('RightKit source mismatch')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ['gate', 'standard', 'out', 'rightkit']:
        parser.add_argument('--' + key, type=lambda s: Path(s).resolve(), required=key in ('gate', 'out'))
    parser.add_argument('--candidate-commit', required=True)
    parser.add_argument('--rightkit-commit', default=PIN)
    parser.add_argument("--native", action="store_true")
    parser.add_argument("--interactive-windows", action="store_true", help="Permit one deliberate visible control on a disposable Windows desktop")
    parser.add_argument("--disposable-product", type=lambda name: Path(name).resolve(strict=True),
                        help="Opt in to packaging, native installation and QA on this disposable application checkout")
    parser.add_argument("--product-commit", help="Exact selected app SHA, defaults to its matrix revision")
    parser.add_argument("--product-config", default="right-release.config.mjs")
    parser.add_argument('--only', choices=MODULES)
    a = parser.parse_args()
    a.out.mkdir(parents=True)
    started = datetime.now(timezone.utc)
    suite = suite_digest(ROOT)
    cases = case_definitions()
    if a.only in (None, 'seam'):
        from generation import case_definitions as seams
        cases.extend(seams())
    rows = {}
    unavailable = None
    errors = []
    for name, module in MODULES.items():
        if a.only and name not in ('source', a.only):
            continue
        fn = 'journey_' + name
        selected = {c['id']: c for c in cases if c['implementation']['function'] == fn}
        if not selected:
            raise ValueError('Missing case definitions for ' + fn)
        r = Journey(a, name, selected, rows)
        reason = 'Missing terminal consumer assertion'
        status = 'fail'
        try:
            if unavailable:
                raise Blocked(unavailable)
            if name != 'source' and not a.standard:
                raise Blocked('Supply --standard')
            getattr(importlib.import_module(module), fn)(r)
        except Blocked as exc:
            status, reason = 'blocked', str(exc)
        except Exception:
            reason = traceback.format_exc()
            errors.append(reason)
        if name == 'source' and rows.get('RK-SOURCE-P', {}).get('status') != 'pass':
            unavailable = reason
        for cid in selected.keys() - rows.keys():
            r.finish(cid, status, reason)
    counts = {s: sum(row['status'] == s for row in rows.values()) for s in ('pass', 'blocked', 'fail', 'not_run')}
    result = 'fail' if errors or counts['fail'] else 'blocked' if counts['blocked'] else 'pass'
    report = dict(schema=SCHEMA, run_id='consumer-' + started.isoformat(), suite_digest=suite,
                  platform=dict(os=platform.system().lower(), arch=platform.machine()),
                  candidate=dict(commit=a.candidate_commit, binary_sha256=digest(a.gate),
                                 rightkit_commit=a.rightkit_commit),
                  started_at=started.isoformat(), finished_at=datetime.now(timezone.utc).isoformat(),
                  results=list(rows.values()), status=result, counts=counts, runner_errors=errors)
    installed = rows.get("RK-INSTALLED-P", {})
    if installed.get("status") == "pass":
        report["candidate"]["product"] = installed["observed"]["application"]
    (a.out / 'results.json').write_text(json.dumps(report, indent=2) + '\n', encoding='utf-8')
    print(json.dumps(dict(counts=counts, errors=errors)))
    return {'pass': 0, 'fail': 1, 'blocked': 2}[result]


if __name__ == '__main__':
    sys.exit(main())
