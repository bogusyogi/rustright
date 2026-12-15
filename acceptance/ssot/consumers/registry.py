"""Concrete consumer checkpoints, independently executed against real production modules."""
SPECS = [
('RK-SOURCE-P','B01','positive','Exact clean paired candidate source','journey_source'),
('RK-GENERATE-P','B02','positive','Generate complete application gate declaration','journey_generation'),
('RK-GENERATE-STABLE-P','B02','positive','Repeated generation is byte identical','journey_generation'),
('RK-GENERATE-MISSING-TEST-N','B02','negative','Omitted required test is rejected by actual comparison','journey_generation'),
('RK-GENERATE-MISSING-OUTPUT-N','C04','negative','Omitted output declaration cannot compare clean','journey_generation'),
('RK-GENERATE-MISSING-LOCK-N','B07','negative','Committed missing Cargo.lock refuses clean generation','journey_generation'),
('RK-GENERATE-REPAIR-P','B02','positive','Repair generator inputs restores deterministic plan','journey_generation'),
('RK-ROOT-STEPS-P','B02','positive','Real RightKit repository produces all mandatory stages','journey_real_steps'),
('RK-ROOT-SUITES-P','G02','positive','Exact desktop and engine QA suite identities retained','journey_real_steps'),
('RK-PACK-P','I04','positive','Archive contains exact Git-pinned public launcher','journey_packaged'),
('RK-ENTRY-P','B01','positive','Real packed launcher calls exact gate revision','journey_packaged'),
('RK-PREFLIGHT-P','C01','positive','Packed preflight starts zero producers','journey_packaged'),
('RK-PREFLIGHT-STORED-N','H01','negative','Actual consumer rejects preflight as package proof','journey_packaged'),
('RK-BUILD-P','H01','positive','Packed entry produces actual package bytes','journey_packaged'),
('RK-WARM-P','D02','positive','Warm packed entry reuses products and tests','journey_packaged'),
('RK-STORED-P','H01','positive','Actual downstream reader accepts real gate stored reply','journey_packaged'),
('RK-ADMIT-P','H03','positive','Actual archive reader admits exact qualified archive','journey_packaged'),
('RK-UNKNOWN-N','H04','negative','Unknown selector refuses without producer work','journey_packaged'),
('RK-BLANK-N','H04','negative','Blank selector refuses without producer work','journey_packaged'),
('RK-DUPLICATE-N','H04','negative','Duplicate valid selector refuses without work','journey_packaged'),
('RK-ARCHIVE-TAMPER-N','H03','negative','Same-size archive tamper is refused read-only','journey_packaged'),
('RK-ARCHIVE-REPAIR-P','H03','positive','Restoring exact bytes restores admission','journey_packaged'),
('RK-OUTPUT-FREE-FAIL-N','H02','negative','Required output-free test failure blocks stored and consumer','journey_packaged'),
('RK-OUTPUT-FREE-REPAIR-P','H02','positive','Repair required QA restores successful actual admission','journey_packaged'),
('RK-OUTPUT-FREE-SKIP-N','H02','negative','Skipped required Node test cannot admit archive','journey_packaged'),
('RK-ENGINE-PIN-N','B01','negative','Foreign engine revision rejected before workload','journey_packaged'),
('RK-WORKFLOW-P','B02','positive','Real generator emits the pinned complete caller','journey_workflow'),
('RK-WORKFLOW-STABLE-P','B02','positive','Actual workflow generator deterministic','journey_workflow'),
('RK-WORKFLOW-TRIGGER-N','I01','negative','Automatic workflow trigger is rejected','journey_workflow'),
('RK-WORKFLOW-PIN-N','I04','negative','Wrong engine source pin rejected','journey_workflow'),
('RK-WORKFLOW-PERMISSION-N','I01','negative','Unapproved write permission rejected','journey_workflow'),
('RK-VERIFIER-P','A05','positive','Actual production verifier accepts its valid isolated controls','journey_verifier'),
('RK-VERIFIER-IDENTITY-N','A05','negative','Actual production verifier rejects damaged exact identities','journey_verifier'),
('RK-TOOLCHAIN-P','C05','positive','Actual Rustup two-home recovery installs exact requested pin','journey_toolchain'),
('RK-TOOLCHAIN-INTERRUPT-N','C05','negative','Actual installer interruption leaves no success marker','journey_toolchain'),
('RK-TOOLCHAIN-PREFLIGHT-N','C05','negative','Preflight never starts missing-pin installation','journey_toolchain'),
]

RECORDS={'B01':['L35','L169','L205','L206'],'B02':['L146','L154','L190','L207'],'B07':['L200'],'C01':['L105','L190'],'C04':['L137','L138'],'C05':['L150','L193'],'D02':['L84','L119'],'G02':['L45','L201'],'H01':['L31','L169','L170','L186','L206'],'H02':['L188','L201'],'H03':['L176','L208'],'H04':['L204'],'I01':['L182','L198'],'I04':['L205','L206','L209'],'A05':['L199','L212']}

def case_definitions():
    from capabilities import extra_cases as capability_cases
    from desktop import extra_cases as desktop_cases
    from installed import extra_cases as installed_cases
    from receipt_checks import extra_cases as receipt_cases
    from go_product import extra_cases as go_product_cases
    from packaged_app import extra_cases as packed_app_cases
    from packaged import extra_cases
    from order import extra_cases as order_cases
    return [dict(id=cid,group_id=gid,polarity=pol,title=title,
        setup='Real pinned RightKit source, one reused committed fixture and original packed launcher.',
        action=title+' through existing production operations; no mocked spawn or gate response.',
        expected='Observe the specifically asserted output, rejection reason and forbidden-work counters.',
        oracle='Actual subprocess exits, retained complete stdout/stderr, independently hashed files and workload ledger.',
        implementation=dict(status='implemented',file="consumers/" + {
            "journey_source":"run_consumers", "journey_generation":"generation",
            "journey_real_steps":"generation", "journey_packaged":"packaged"
        }.get(fn, "workflow") + ".py",function=fn,test_ids=[cid]),
        execution_kind='evidence-validator' if fn=='journey_verifier' else 'consumer-journey',
        runtime_qualification=fn!='journey_verifier', platforms=['windows','macos','linux'],
        record_ids=RECORDS[gid],qualification_limit='This exact assertion only. Synthetic verifier-input controls never establish native or application qualification.')
        for cid,gid,pol,title,fn in SPECS] + extra_cases() + order_cases() + capability_cases() + desktop_cases() + installed_cases() + go_product_cases() + packed_app_cases() + receipt_cases()
