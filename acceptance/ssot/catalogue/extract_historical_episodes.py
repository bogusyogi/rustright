#!/usr/bin/env python3
"""Preserve exact archive run-table episodes, separately from numbered defects.

This is an archival cross-reference, never an executable test or a new bug count.
"""
import argparse,hashlib,json,re
from pathlib import Path

def extract(source):
    raw=source.read_bytes();lines=raw.decode().splitlines();section=None;table=None;headers=None;rows=[];serial={}
    if hashlib.sha1(b"blob "+str(len(raw)).encode()+b"\0"+raw).hexdigest() != "f2ec4d0cbdc241b3a6b636e9695702cb74f10cb1":raise ValueError("Expected the reviewed e7e87f35 SSOT blob")
    for n,line in enumerate(lines,1):
        match=re.match(r'^### (5\.[35]) ',line)
        if match:section=match[1];table=None;headers=None
        elif line.startswith('### '):section=None;table=None;headers=None
        if not section:continue
        t=re.match(r'^\*\*Table ([12])\.',line)
        if t:table=t[1];headers=None
        if not table or not line.startswith('|'):continue
        cells=[x.strip() for x in re.split(r'(?<!\\)\|',line.strip('|'))]
        if headers is None:headers=cells;continue
        if all(re.fullmatch(r'[: -]+',x) for x in cells):continue
        key=f'{section}-T{table}';serial[key]=serial.get(key,0)+1
        rid='EP-'+key.replace('.','_')+'-'+str(serial[key]).zfill(3)
        text=line.lower();groups=[]
        rules=[('F02',['no end','no verdict','running','unknown job','without a verdict']),('J01',['not named','not traced','no log','exit code','no record','error']),('B07',['lock file','--locked','lockfile']),('B01',['pin','trusted','parser','platform name']),('D02',['cache','divergence','warm']),('D07',['started 2 times','sent 2 times','processes']),('E03',['--no-run','cargo test']),('E05',['stalled','timeout','deadline']),('F01',['broker-shutdown','broker-admission','silent']),('H02',['not measured','unsigned','no failing','failed test']),('H05',['package','signing','registry admission']),('I04',['promot','accepted','sealed']),('J02',['gap','measure','compile,'])]
        for g,words in rules:
            if any(w in text for w in words):groups.append(g)
        if not groups:groups=['J01']
        rows.append({'id':rid,'namespace':'historical-run-episode','section':section,'table':int(table),'source_line':n,'original_text':line,'cells':cells,'headers':headers,'group_ids':groups,
          'group_mapping_status':'semantic triage only; explicit regression equivalence remains required','overlaps_numbered_inventory':True,'unique_bug_claim':False,
          'historical_cause_status':'not established by this table transcription','source_url':'https://github.com/bogusyogi/rustright-archive/blob/e7e87f35dd75f991b495caa1420407f3c96ee189/docs/audits/loop-2026-11-10/SSOT.md#L'+str(n),
          'provenance_limit':'Exact SSOT blob verified before extracting rows. This is historical evidence only.'})
    return {'schema':'rustright.historical-run-episodes/1','source_local_sha256':hashlib.sha256(raw).hexdigest(),'source_local_bytes':len(raw),'inventory_boundary':'Exact rows from archive sections5.3 and5.5 tables1 and2; overlapping incidents, not an exhaustive count of distinct bugs or every unnumbered narrative.','counts_by_table':serial,'episodes':rows}

def main():
    p=argparse.ArgumentParser();p.add_argument('--source',type=Path,required=True);p.add_argument('--out',type=Path,default=Path(__file__).with_name('historical-run-episodes.json'));a=p.parse_args()
    r=extract(a.source);a.out.write_text(json.dumps(r,ensure_ascii=False,indent=2)+'\n');print(json.dumps({'counts':r['counts_by_table'],'total':len(r['episodes'])}))
if __name__=='__main__':main()
