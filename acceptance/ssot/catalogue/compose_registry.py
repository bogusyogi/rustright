"""Explicitly compose authored assertion registries; never infer proof from group names."""
from pathlib import Path
import copy,importlib.util,sys

def load_registry(root, rel):
    root=Path(root).resolve();p=(root/rel).resolve()
    if not p.is_relative_to(root) or not p.is_file():raise ValueError('Invalid registry '+rel)
    name='registry_'+rel.replace('/','_').replace('.','_')
    spec=importlib.util.spec_from_file_location(name,p);mod=importlib.util.module_from_spec(spec);sys.modules[name]=mod;spec.loader.exec_module(mod)
    return copy.deepcopy(mod.case_definitions())

def compose_registries(cat, root, registry_paths):
    gids={g['id']:g for g in cat['groups']};records={r['id']:r for r in cat['records']};ids={c['id'] for c in cat['cases']};counts=[]
    for rel in registry_paths:
        cases=load_registry(root,rel);local={c['id'] for c in cases}
        for c in cases:
            if c['id'] in ids:raise ValueError('Duplicate assertion '+c['id'])
            ids.add(c['id']);g=gids[c['group_id']]
            c.setdefault('family_id',g['family_id']);c.setdefault('record_ids',g['record_ids']);c.setdefault('execution_kind','journey');c.setdefault('evidence_status','not_run')
            c['registry_source']=rel;c['related_records_are_not_full_coverage']=True
            if c.get('paired_positive'):c['paired_case_id']=c['paired_positive']
            elif c['id'].endswith(('-P','-N')):
                other=c['id'][:-1]+('N' if c['polarity']=='positive' else 'P')
                if other in local:c.setdefault('paired_case_id',other)
            c.setdefault('qualification_limit','Only the explicitly named assertion, not automatically every statement in its parent group.')
            cat['cases'].append(c);g.setdefault('executable_variant_case_ids',[]).append(c['id'])
            for rid in c['record_ids']:
                if rid not in records:raise ValueError('Unknown source record '+rid+' from '+c['id'])
                records[rid].setdefault('related_executable_case_ids',[]).append(c['id'])
                if c['id'] not in records[rid]['case_ids']:records[rid]['case_ids'].append(c['id'])
        counts.append({'path':rel,'cases':len(cases)})
    cat['metadata'].update(registries=counts,all_control_count=len(cat['cases']),cases=len(cat['cases']),positive_cases=sum(c['polarity']=='positive' for c in cat['cases']),negative_cases=sum(c['polarity']=='negative' for c in cat['cases']),executable_checkpoint_count=sum(c.get('implementation',{}).get('status')=='implemented' for c in cat['cases']),historical_contract_design_count=sum(c['id'].startswith(('G-','V-')) for c in cat['cases']))
    return cat

def derive_composite(required_case_ids, rows):
    if not required_case_ids or len(required_case_ids)!=len(set(required_case_ids)):raise ValueError('Explicit unique leaf assertions required')
    by={}
    for r in rows:
        if r['case_id'] in by:raise ValueError('Duplicate terminal assertion')
        by[r['case_id']]=r
    missing=[c for c in required_case_ids if c not in by];failed=[c for c in required_case_ids if by.get(c,{}).get('status')=='fail'];incomplete=[c for c in required_case_ids if c in by and by[c]['status']!='pass']
    return {'status':'fail' if failed else 'blocked' if missing or incomplete else 'pass','required_case_ids':required_case_ids,'missing':missing,'failed':failed,'incomplete':incomplete,'evidence':sorted({p for c in required_case_ids if c in by for p in by[c].get('evidence',[])})}
