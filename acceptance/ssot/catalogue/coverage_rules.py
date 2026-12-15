"""Corrections to derived requirements; original SSOT text is immutable."""
import json
from pathlib import Path

def apply_review(cat, root):
    root=Path(root)
    scope=cat['metadata']['delivery_scope']
    scope['optional_repositories']=['Orthic-Labs/legion']
    scope['required_repository_ids']=[x for x in scope['repository_ids'] if x!='Orthic-Labs/legion']
    scope['required_repository_count']=len(scope['required_repository_ids'])
    scope['selected_repository_count']=len(scope['repository_ids'])
    scope['authority_note']='Final-pack 01-OWNER-DECISIONS OD-14: Legion is optional. Reference inventory is not a blanket release prerequisite.'
    groups={g['id']:g for g in cat['groups']}
    # Preserve the three-host capability controls in the original delivery.
    # L29 also requires the separate named product, where its installer runs.
    installed = ('Build a selected real application installer through the public entry. Install that exact package '
                 'on Windows and macOS and bind the required installed-app journeys to its source and file hashes.')
    groups['A07']['title']='Packaged capabilities and installed application acceptance'
    groups['A07']['oracle'] += ' '+installed+' Fixture success alone cannot close L29.'
    for c in cat['cases']:
        if c['group_id']=='A07':
            c['title']='Packaged Cargo, Go and Node products — '+c['polarity']
            c['qualification_limit']='The three-system fixture does not qualify application installation. RK-INSTALLED-P/N require both desktop hosts.'
        c.setdefault('fault_mode','valid_control' if c['polarity']=='positive' else 'input_or_state_fault')
        if c['group_id']=='A01':c.update(execution_kind='documentary',required_for_current_delivery=False)
        if c['group_id'] in {'A02','A03','A04','A05','A06'}:c['runtime_qualification']=False
    for r in cat['records']:
        p=r['provenance']
        p.setdefault('url',p.get('source_url',''))
        p.setdefault('commit',p.get('source_commit',''))
        if not r.get('required_behavior'):
            r['required_behavior']='; '.join(groups[x]['title']+': '+groups[x]['oracle'] for x in r['group_ids'])
            r['required_behavior_origin']='Derived from reviewed linked behavior groups; original annex wording remains preserved.'
        if r['id']=='L29':
            r['required_behavior']=installed
            r['required_oracle']=installed
            r['disposition']='Applicable'
            r['review_note']='Corrected earlier derived requirement that replaced named-app acceptance with capability fixtures. The original observation explicitly requires real app packaging and qualification; no current pass closes it without actual installed-app evidence.'
            r['historical_closure_note']='OPEN until a selected real app package/install/required installed QA journey is established on each required native host.'
        if r['id']=='L212':
            r['historical_root_cause_status']='unresolved'
            r['historical_closure_note']='The original Windows failure remains unexplained. Later prevention or diagnostic passes cannot retroactively establish its root cause.'
    episode=root/'catalogue/historical-run-episodes.json'
    if episode.is_file():cat['historical_run_episodes']=json.loads(episode.read_text())
    cat['metadata']['review_date']='2026-12-15'
    cat['metadata']['source_inventory_boundary']='215 numbered L0–L214 observations plus 77 overlapping annex records. Additional archive run-table episodes are preserved separately. Neither total claims every unnumbered historical paragraph or a unique-bug count.'
    cat['metadata']['current_decision_corrections']=[x.replace('Current delivery selects fourteen named Right-suite repositories','Current reference selection names thirteen required Right-suite repositories and optional Legion') for x in cat['metadata']['current_decision_corrections']]
    return cat
