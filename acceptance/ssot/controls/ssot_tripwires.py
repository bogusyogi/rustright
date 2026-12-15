#!/usr/bin/env python3
"""Executable E2E acceptance for the *requirement-to-test evidence chain*.

This runs the production pack's catalogue/qualification validators against one
intact register and controlled corruptions. It is NOT a substitute for running
the gate. A recorded PASS here protects mapping/evidence integrity only.
"""
from __future__ import annotations
import argparse, copy, hashlib, json, sys, tempfile
from pathlib import Path
from datetime import datetime, timezone

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT/'tools'))
from packlib import catalogue_errors, implementation_errors, suite_digest, result_errors
from verify_pack import lock_errors, qualification_errors

CAT_PATH = ROOT/'catalogue'/'requirements.json'


def ensure(cond, explanation):
    if not cond: raise AssertionError(explanation)


def run():
    cat = json.loads(CAT_PATH.read_text())
    rows=[]
    def check(name, fn):
        try:
            result=fn(); rows.append({'id':name,'status':'pass','observation':result or 'Required condition detected'})
        except Exception as exc:
            rows.append({'id':name,'status':'fail','observation':type(exc).__name__+': '+str(exc)})
    def good_inventory():
        ensure(not catalogue_errors(cat), 'Intact SSOT catalogue unexpectedly invalid')
        ensure(len(cat['records'])==292, '215 + 77 observation register is incomplete')
        ensure(len(cat['groups'])==53, '53 behavior groups must be present')
        ensure({r['id'] for r in cat['records']} >= {'L'+str(i) for i in range(215)}, 'L0–L214 missing')
        ensure(sum(r['namespace']!='L' for r in cat['records'])==77,'annex record lost')
        return '292 source records and 53 groups intact; no source result is interpreted as gate acceptance'
    check('MAP-001-intact-SSOT-register',good_inventory)
    check('MAP-002-source-and-executable-lock', lambda: (ensure(not lock_errors(ROOT,cat), 'Locked original source or cases changed'), 'Independent digest and file manifest match')[1])
    check('MAP-003-claimed-bindings-exist', lambda: (ensure(not implementation_errors(ROOT,cat),'Case claims a nonexistent executable function'),'All currently claimed implemented case bindings exist')[1])
    def mutant(name,change,reason):
        def trial():
            d=copy.deepcopy(cat);change(d)
            failures=catalogue_errors(d)
            ensure(any(reason in e for e in failures),f'Corruption not caught as {reason}; received {failures[:4]}')
            return 'Refused deliberately corrupted register: '+next(e for e in failures if reason in e)
        check(name,trial)
    mutant('MAP-004-deleted-numbered-failure',lambda d:d['records'].__setitem__(slice(None),[r for r in d['records'] if r['id']!='L29']),'INVENTORY:')
    mutant('MAP-005-deleted-annex-failure',lambda d:d['records'].__setitem__(slice(None),[r for r in d['records'] if r['id']!='LR10-3']),'INVENTORY:')
    mutant('MAP-006-deleted-group',lambda d:d['groups'].__setitem__(slice(None),[g for g in d['groups'] if g['id']!='H02']),'INVENTORY:')
    mutant('MAP-007-missing-positive',lambda d:d['groups'][0].update(positive_case_ids=[]),'PAIR:')
    mutant('MAP-008-missing-negative',lambda d:d['groups'][0].update(negative_case_ids=[]),'PAIR:')
    mutant('MAP-009-wrong-negative-polarity',lambda d:d['cases'].__setitem__(next(i for i,c in enumerate(d['cases']) if c['id']==d['groups'][0]['negative_case_ids'][0]),dict(next(c for c in d['cases'] if c['id']==d['groups'][0]['negative_case_ids'][0]),polarity='positive')),'PAIR:')
    mutant('MAP-010-unknown-test-reference',lambda d:d['records'][29]['case_ids'].append('G-NONEXISTENT-N'),'LINK:')
    mutant('MAP-011-missing-independent-oracle',lambda d:d['cases'][0].update(oracle=''),'ASSERTION:')
    mutant('MAP-012-missing-expected-result',lambda d:d['cases'][0].update(expected=''),'ASSERTION:')
    mutant('MAP-013-reused-record-id',lambda d:d['records'].append(copy.deepcopy(d['records'][29])),'IDS:')
    def changed_original():
        m=copy.deepcopy(cat);m['records'][29]['original_text']+='\nunauthorized rewrite'
        errs=lock_errors(ROOT,m)
        ensure(any('source records' in e for e in errs),f'Source rewrite not detected: {errs}')
        return 'Changed SSOT wording invalidates the locked source hash'
    check('MAP-014-source-text-rewritten',changed_original)
    def nonexistent_function():
        m=copy.deepcopy(cat)
        c=next(x for x in m['cases'] if x.get('implementation',{}).get('status')=='implemented')
        c['implementation']['function']='never_existing_acceptance_function'
        errs=implementation_errors(ROOT,m)
        ensure(any('missing function' in e for e in errs),f'False implementation accepted: {errs}')
        return 'A claimed executable function must actually exist in source'
    check('MAP-015-fake-executable-binding',nonexistent_function)
    # Reports are validated against the actual catalogue; historical passes cannot
    # be stitched together to satisfy a new candidate or a missing platform.
    def empty_false_green():
        wrong={'schema':'rustright.acceptance-results/1','run_id':'fake-run',
          'scope':'coordinated-acceptance','manifest_complete':True,
          'candidate':{'commit':'a'*40,'binary_sha256':'b'*64,'source_binding_verified':True,'distribution_consumption_verified':True},
          'platform':{'os':'windows','arch':'x86_64'},'suite_digest':suite_digest(ROOT),
          'started_at':'2026-12-15T00:00:00Z','finished_at':'2026-12-15T00:00:01Z',
          'status':'pass','results':[]}
        errs=qualification_errors(cat,[wrong],'a'*40,['windows/x86_64'])
        ensure(any('missing' in e or 'not implemented' in e for e in errs),f'Empty pass was accepted: {errs}')
        return f'Full qualification refused {len(errs)} missing/unimplemented required controls'
    check('MAP-016-empty-green-does-not-qualify',empty_false_green)
    def old_run_does_not_qualify():
        wrong={'schema':'rustright.acceptance-results/1','run_id':'old-run','scope':'coordinated-acceptance','manifest_complete':True,
          'candidate':{'commit':'a'*40,'binary_sha256':'b'*64},'platform':{'os':'windows','arch':'x86_64'},
          'suite_digest':'0'*64,'finished_at':'2026-12-15T00:00:01Z','status':'pass','results':[]}
        e=qualification_errors(cat,[wrong],'c'*40,['windows/x86_64'])
        ensure(any('no run for' in x for x in e),f'Old candidate admitted: {e}')
        return 'Green from another revision cannot qualify this candidate'
    check('MAP-017-other-candidate-green-rejected',old_run_does_not_qualify)
    def partial_evidence_refused():
        c=next(x for x in cat['cases'] if x.get('implementation',{}).get('status') not in (None,'implemented'))
        sample={'schema':'rustright.acceptance-results/1','run_id':'case-test','candidate':{'commit':'a'*40,'binary_sha256':'b'*64},
          'platform':{'os':'linux','arch':'x86_64'},'suite_digest':suite_digest(ROOT),'finished_at':'2026-12-15T00:00:01Z',
          'results':[{'case_id':c['id'],'group_id':c['group_id'],'polarity':c['polarity'],'status':'pass',
                      'observed':'some unrelated result','evidence':['unrelated.json'],'gate_mocked':False}]}
        e=result_errors(sample,cat,suite_digest(ROOT))
        ensure(any('unimplemented' in x or 'partial' in x for x in e),f'Unbound case accepted as pass: {e}')
        return 'A designed or partial test cannot be marked passing from an unrelated result'
    check('MAP-018-unimplemented-claimed-passing-refused',partial_evidence_refused)
    def no_cross_platform_green():
        e=qualification_errors(cat,[],'a'*40,['windows/x86_64','macos/arm64','linux/x86_64'])
        ensure(sum('no run for' in x for x in e)==3,'Unrun platforms were counted qualified')
        return 'Each required host needs its own exact-candidate report'
    check('MAP-019-cross-platform-proof-required',no_cross_platform_green)
    def case(data, cid):
        return next(item for item in data['cases'] if item['id']==cid)
    def cut_source_link(data):
        row=next(item for item in data['records'] if item['id']=='L29')
        row['case_ids'].remove('V-packaging-installed-publication-N')
    mutant('MAP-020-one-way-source-link',cut_source_link,'LINK:')
    mutant('MAP-021-recursive-proof',lambda d:case(d,'G-A07-P').update(assertion_ids=['G-A07-P']),'BINDING:')
    mutant('MAP-022-missing-host-prerequisite',lambda d:case(d,'G-F04-P').update(
        host_assertion_ids={'windows':['nonexistent-desktop-witness']}),'BINDING:')
    mutant('MAP-023-no-negative-baseline',lambda d:case(d,'G-A07-N').pop('paired_case_id'),'BINDING:')
    def stale_scope(data):
        next(r for r in data['records'] if r['id']=='LR16.3-b2')['coverage_status']='designed_unbound'
    def lose_direct(data):
        next(r for r in data['records'] if r['id']=='L169')['related_executable_case_ids']=[]
    def impossible_host(data):
        control=case(data,'V-pid-and-boot-reuse-N')
        control['host_assertion_ids']['windows']=list(control['host_assertion_ids']['linux'])
    mutant('MAP-024-non-runtime-binding-label',stale_scope,'SCOPE:')
    mutant('MAP-025-no-direct-assertion',lose_direct,'LINK:')
    mutant('MAP-026-inapplicable-host-prerequisite',impossible_host,'HOST:')
    return rows


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out',required=True)
    args=parser.parse_args()
    output=Path(args.out);output.parent.mkdir(parents=True,exist_ok=True)
    rows=run();counts={s:sum(r['status']==s for r in rows) for s in ('pass','fail')}
    report={'schema':'rustright.ssot-map-selftest/2','finished_at':datetime.now(timezone.utc).isoformat(),
       'scope':'MAP controls evaluate evidence chain only; no gate execution, native qualification, or app delivery',
       'source_sha256':hashlib.sha256(CAT_PATH.read_bytes()).hexdigest(),'checks':rows,'counts':counts}
    output.write_text(json.dumps(report,indent=2)+'\n')
    print(json.dumps({'report':str(output),'counts':counts,'source_records':292,'behavior_groups':53}))
    return 1 if counts['fail'] else 0
if __name__=='__main__':raise SystemExit(main())
