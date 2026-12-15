"""Reviewed control-to-assertion relationships. Never infer them from group IDs."""
from collections import Counter
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from compose_registry import derive_composite


def bindings(catalogue):
    result = {}
    ids = {c['id'] for c in catalogue['cases']}

    def resolve(key):
        if not key.startswith('@'):
            if key not in ids:
                raise ValueError('Absent leaf ' + key)
            return key
        matches = [i for i in ids if i.startswith('GO-Test' + key[1:]) and not i[len('GO-Test' + key[1:]):][:1].isdigit()]
        if len(matches) != 1:
            raise ValueError(f'Ambiguous Go assertion {key}: {matches}')
        return matches[0]

    def pair(key, positive, negative):
        stem = ('G-' if len(key) == 3 else 'V-') + key
        for suffix, leaves in (('-P', positive), ('-N', negative)):
            if leaves:
                result[stem + suffix] = [resolve(i) for i in leaves.split()]

    for group in ('A02','A03','A04','A05','A06'):
        pair(group, f'EVID-{group}-P', f'EVID-{group}-N')
    pair('A07','RK-FIXTURE-P','RK-FIXTURE-N')
    pair('A08', 'HIST-host-access-P', 'HIST-host-access-N')
    pair('B01', 'RK-PACK-P RK-ENTRY-P RK-INSTALL-P', 'RK-ENGINE-PIN-N')
    pair('B02', 'RK-GENERATE-P RK-GENERATE-STABLE-P RK-ROOT-STEPS-P RK-ROOT-SUITES-P RK-WORKFLOW-P RK-WORKFLOW-STABLE-P SEAM-04-valid-verifier TARGET-WORKFLOW-app-check-preserved-P TARGET-NATIVE-caller-P',
         'RK-GENERATE-MISSING-TEST-N SEAM-05-missing-desktop SEAM-06-missing-rke2e SEAM-07-same-count-substitution TARGET-WORKFLOW-app-check-preserved-N TARGET-NATIVE-caller-N')
    pair('B03', 'RK-CAPABILITIES-P @L178 TARGET-PLAN-discover-cargo-P TARGET-PLAN-discover-go-P TARGET-PLAN-discover-node-P', 'RK-CAPABILITIES-N TARGET-PLAN-discover-cargo-N TARGET-PLAN-discover-go-N TARGET-PLAN-discover-node-N')
    pair('B04', 'HIST-parser-upgrade-P', 'HIST-parser-upgrade-N')
    pair('B05', '@L170 @L31 RUN-B05-P TRANSPORT-local-ci-P TRANSPORT-cold-ci-only-P', '@L6 RUN-D01-N')
    pair('B06', 'HIST-native-hidden-P', 'HIST-native-hidden-N @StandInBlockingWorksThroughCargo')
    pair('B07', '@L200', '@L200')
    pair('C01', 'RUN-C01-P @L36', 'RUN-C01-N')
    pair('C02', 'RUN-C02-P HIST-missing-command-P', 'HIST-missing-command-N @L192 @L155A')
    pair('C03', '@L181 @L183', '@L181 @L183')
    pair('C04', 'HIST-native-embedded-P HIST-native-embedded-N @L157', '@L157')
    pair('C05', 'RK-TOOLCHAIN-P', 'RK-TOOLCHAIN-INTERRUPT-N')
    pair('C06', '@L127 HIST-setup-output-P HIST-setup-tracked-P', 'HIST-setup-output-N HIST-setup-stamp-N')
    pair('C07', '@L101 @L192 @L42', '@L101 @L192')
    pair('D01', 'RUN-D01-P HIST-queue-source-P', 'HIST-queue-source-N')
    pair('D02', 'RUN-D02-P @L130', '@L26')
    pair('D03', 'HIST-native-mixed-P HIST-native-tool-bytes-P @L160', '@L152 HIST-native-tool-bytes-N')
    pair('D04', '@L67 HIST-native-embedded-N UP-TestNativeCargo--frontend HIST-staged-repair-P', 'HIST-producer-seal-N RUN-D02-N HIST-staged-repair-N')
    pair('D05', 'HIST-native-shared-P HIST-native-shared-N UP-TestNativeCargo--reuse', 'HIST-native-variant-N @RR01TwoSourcesOfOne')
    pair('D06', 'HOSTED-D06-P @L133', 'HOSTED-D06-N @L133')
    pair('D07', '@L25', '@GitObserverDetectsPerFileLookup')
    pair('E01', '@L24 @L74 RUN-E03-P-go-lock', '@L24 RUN-E01-N-broker')
    pair('E02', '@L75', 'HIST-queue-three-N @L75')
    pair('E03', '@ACompileGoesOnWhileAnother UP-TestRecoveryCancellationQueueProgressAndRestart--tests_release_compile_lane_and_receive_budgeted_threads', 'HIST-native-hidden-N')
    pair('E04', 'HIST-parallel-checks-P HIST-timeline-P', '@L123')
    pair('E05', '@L177 RUN-E05-P', '@L96 RUN-E05-N')
    pair('F01', '@L20 RUN-F01-P-broker', '@CorruptHeartbeatWithLiveOwner')
    pair('F02', '@L179 @L114 RUN-F02-P', '@L114')
    pair('F03', '@L98 UP-TestRecoveryCancellationQueueProgressAndRestart--cancel_ends_descendants_and_the_next_request_progresses',
         'UP-TestRecoveryCancellationQueueProgressAndRestart--killed_runner_is_interrupted_its_child_ends_and_queue_moves')
    pair('G01', '@L31 @L149 HIST-native-doctest-P HIST-native-lint-P', '@L149')
    pair('G02', 'HIST-go-skip-P HIST-native-doctest-P RK-OUTPUT-FREE-REPAIR-P HIST-go-vet-only-P HIST-node-suites-P', 'HIST-go-zero-N HIST-go-skip-N HIST-go-vet-only-N HIST-node-suites-N')
    pair('G03', '@StandInOnePassLintsWhileItCompiles', '@StandInOnePassLintsWhileItCompiles HIST-native-lint-N')
    admission = 'RK-BUILD-P RK-WARM-P RK-COLD-STORED-P RK-STORED-P RK-ADMIT-P RK-PUBLICATION-P'
    pair('H01', admission, 'RK-PREFLIGHT-STORED-N')
    pair('H02', admission, 'RK-OUTPUT-FREE-FAIL-N RUN-H02-N HIST-node-suites-N HIST-go-vet-only-N')
    pair('H03', admission, 'RK-ARCHIVE-TAMPER-N HIST-producer-seal-N')
    pair('H04', admission, 'RK-DUPLICATE-N @L204')
    pair('H05', 'RK-RELEASE-ORDER-P RK-RECEIPT-P TARGET-RELEASE-missing-outcome-P TARGET-RELEASE-unsupported-provider-P',
         'RK-RELEASE-QA-REQUIRED-N RK-RECEIPT-N TARGET-RELEASE-missing-outcome-N')
    pair('packaging-installed-publication','RK-RELEASE-ORDER-P TARGET-RELEASE-missing-outcome-P', 'RK-RELEASE-CYCLE-N')
    pair('I01', '@L170 TRANSPORT-local-ci-P TRANSPORT-cold-ci-only-P RK-WORKFLOW-P', 'RK-WORKFLOW-TRIGGER-N')
    pair('I02', 'HOSTED-I02-P', 'HOSTED-I02-N')
    pair('I03', 'RK-ARGV-P RK-PUBLISH-ROUTE-P SEAM-03-complete-plan', 'RK-ARGV-N SEAM-07-same-count-substitution')
    pair('I04', 'HOSTED-I04-P RK-INSTALL-P', 'HOSTED-I04-N')
    pair('J01', 'HIST-progress-live-P HIST-terminal-cause-P @L202', 'HIST-terminal-cause-N @L202')
    pair('J02', 'HIST-timeline-P', 'HIST-timeline-N')
    pair('packaged-helper-cleanup','RK-HELPER-CLEANUP-P','RK-HELPER-CLEANUP-N')
    pair('windows-long-response-file', '@L149', '@L149')
    pair('progress-before-terminal', 'HIST-progress-live-P', 'HIST-progress-live-N')
    pair('go-cgo-native-containment', 'HIST-cgo-child-P', 'HIST-cgo-child-N')
    pair('owner-release-before-success', '@LetGoGateCIAnswersOnlyWhenItsRunnerHasLetGo', '@LetGoGateWaitAnswersOnlyWhenTheRunnerHasLetGo')
    pair('pid-and-boot-reuse', '@L98 @RecoveryAKilledRunnerIsCleanedUpAndTheNextJobRuns', '@RecoveredJobIgnoresUnrelatedLiveProcessNamedInOldRecord')
    pair('private-provider-handoff', 'TARGET-RELEASE-unsupported-provider-P', 'TARGET-RELEASE-unsupported-provider-N')
    pair('git-modes', '@AnnexLR103', '@AnnexLR103')
    pair('outcome-identity-swap', 'RK-IDENTITY-SET-P', 'RK-IDENTITY-SET-N')
    pair('legitimate-cache-miss', 'HIST-native-embedded-N', '@L94 HIST-native-embedded-N')
    pair('preflight-no-compiler', 'RUN-C01-P RK-PREFLIGHT-P', 'RUN-C07-N-hidden-go')
    pair('preflight-all-static-errors', 'RUN-C02-P', 'RUN-C02-N @L105')
    pair('ci-only-cold', 'TRANSPORT-cold-ci-only-P TRANSPORT-local-cold-P', 'TRANSPORT-local-cold-N')
    pair('ci-only-warm', 'TRANSPORT-warm-ci-only-P TRANSPORT-local-warm-P', 'TRANSPORT-local-warm-N')
    pair('ci-only-busy-lane', 'TRANSPORT-busy-lane-P', 'TRANSPORT-busy-lane-N')
    pair('ci-local-failure', 'TRANSPORT-local-ci-P', 'TRANSPORT-local-ci-N')
    pair('private-ci-refusal', 'TRANSPORT-private-local-P', 'TRANSPORT-private-local-N TRANSPORT-public-guard-N TRANSPORT-warm-ci-only-N')
    pair('frontend-only-rust-unchanged', 'HIST-native-mixed-P', 'HIST-native-mixed-N UP-TestNativeCargo--frontend')
    pair('embedded-frontend-rust-changes', 'HIST-native-embedded-P', 'HIST-native-embedded-N')
    pair('go-only-build-store','RK-GO-PRODUCT-P HIST-go-vet-only-P','RK-GO-PRODUCT-N HIST-go-vet-only-N')
    pair('go-only-test-failure', 'HIST-go-fail-P', 'HIST-go-fail-N')
    pair('same-size-tamper', 'RK-ADMIT-P HIST-producer-seal-P HIST-staged-repair-P', 'RK-ARCHIVE-TAMPER-N HIST-producer-seal-N HIST-staged-repair-N')
    for name in ('unknown', 'blank'):
        pair('selector-' + name, 'RK-STORED-P', 'RK-' + name.upper() + '-N RUN-H04-N-' + name)
    for name in ('missing','pending','cancelled','stale'):
        pos = 'RK-PUBLICATION-P' + (' RK-RESUMED-OUTCOME-P' if name in ('pending','cancelled') else '')
        pair(name + '-output-free', pos, 'RK-' + name.upper() + '-OUTCOME-N')
    pair('skipped-output-free', 'RK-OUTPUT-FREE-REPAIR-P HIST-go-skip-P HIST-node-suites-P', 'RK-OUTPUT-FREE-SKIP-N HIST-go-skip-N HIST-node-suites-N')
    pair('formatted-compile-error', 'HIST-native-type-error-P', 'HIST-native-type-error-N')
    pair('queue-created-before-id', '@L179', '@QueueObserverDetectsMissingPersistence')
    pair('discovery-active-under-probes','RK-PROBES-P','RK-PROBES-N')
    pair('repo-build-no-deploy','RK-PRODUCER-P','RK-PRODUCER-N')
    pair('trim-cancellation', 'UP-TestRecoveryCancellationQueueProgressAndRestart--job_waits_while_trim_holds_the_build_folders_then_runs_once', '@L203')
    pair('installer-preflight-refusal', 'RK-TOOLCHAIN-PREFLIGHT-N', 'RK-TOOLCHAIN-PREFLIGHT-N RK-TOOLCHAIN-P')
    pair('native-missing-command', '@L192', '@L192')
    pair('D08','HIST-trim-pin-P','HIST-trim-pin-N')
    pair('admission-after-observation-error','HIST-owner-record-P','HIST-owner-record-N')
    pair('F04','HIST-owned-child-P','HIST-owned-child-N')
    pair('windows-console','RK-CONSOLE-P','RK-CONSOLE-N')
    return result


def bind(catalogue):
    by_id = {c['id']: c for c in catalogue['cases']}
    for cid, leaves in bindings(catalogue).items():
        case = by_id[cid]
        if cid == 'G-F02-N':
            case['platforms'] = ['windows']
        case['implementation'] = dict(status='implemented', file='catalogue/bindings.py',
                                      function='evaluate', test_ids=leaves,
                                      binding_scope='All explicitly listed assertions in one coordinated run.')
        case['assertion_ids'] = leaves
        if cid in ('G-E01-P','G-E01-N','G-E03-P','G-E03-N'):
            stem = 'HIST-native-lease-' if cid.startswith('G-E01-') else 'HIST-native-held-'
            leaves_for_linux = [stem + 'P'] + ([stem + 'N'] if cid.endswith('-N') else [])
            case['host_assertion_ids'] = {'linux': leaves_for_linux}
        if cid == 'V-pid-and-boot-reuse-N':
            unix = 'GO-TestL38L117AnIdRecordedForADeadRunnersStepThatNamesAnotherProcessIsNeitherEndedNorWaitedFor'
            case['host_assertion_ids'] = {host: [unix] for host in ('linux', 'macos')}
        if cid in ('G-C02-P','G-C02-N'):
            case['host_assertion_ids'] = {'linux':['GO-TestL155DeclaredLibraryIsCheckedBeforeCargoAndOnReuse']}
        if cid in ('G-H05-P','G-H05-N'):
            installed = ['RK-INSTALLED-P'] + (['RK-INSTALLED-N'] if cid.endswith('-N') else [])
            case['host_assertion_ids'] = {host: installed for host in ('windows', 'macos')}
        if cid.startswith('V-admission-after-observation-error-'):
            extra = ['HIST-observation-P'] + (['HIST-observation-N'] if cid.endswith('-N') else [])
            case['host_assertion_ids'] = {host: extra for host in ('linux', 'macos')}
        if cid in ('G-F04-P','G-F04-N'):
            case['host_assertion_ids'] = {'windows':['RK-CONSOLE-P'] + (['RK-CONSOLE-N'] if cid.endswith('-N') else [])}
    records = {row['id']: row for row in catalogue['records']}
    for case in by_id.values():
        for rid in case['record_ids']:
            record = records[rid]
            if case['id'] not in record['case_ids']:
                record['case_ids'].append(case['id'])
            if case['id'].startswith('V-') and case['id'] not in record['explicit_variant_case_ids']:
                record['explicit_variant_case_ids'].append(case['id'])
    for record in records.values():
        relevant = [by_id[i] for i in record['case_ids'] if by_id[i].get('required_for_current_delivery') is not False]
        if record['gate_runtime_obligation']:
            record['coverage_status'] = ('deferred' if not relevant else
                                         'bound' if all(c['implementation']['status']=='implemented' for c in relevant)
                                         else 'incomplete')
    for group in catalogue['groups']:
        attached = [c for c in by_id.values() if c['group_id'] == group['id']]
        required = [c for c in attached if c.get('required_for_current_delivery') is not False]
        group['coverage_status'] = ('documentary' if not required else
                                   'bound' if all(c['implementation']['status']=='implemented' for c in required)
                                   else 'incomplete')
        group['required_controls'] = [c['id'] for c in required]
    counts = Counter(c['implementation']['status'] for c in by_id.values())
    catalogue['metadata'].update(executable_checkpoint_count=counts['implemented'],
                                 implementation_counts=dict(counts),
                                 composite_count=sum('assertion_ids' in c for c in by_id.values()))


def evaluate(catalogue, results, host):
    """Use original runner evidence, never other derived results or past runs."""
    raw = list(results.values())
    for case in catalogue['cases']:
        if not case.get('assertion_ids'):
            continue
        cid = case['id']
        if cid in results:
            raise ValueError('Runner supplied a derived control: ' + cid)
        needed = list(case['assertion_ids'])
        baseline = case.get('paired_case_id') if case['polarity'] == 'negative' else None
        if baseline:
            positive = next(c for c in catalogue['cases'] if c['id'] == baseline)
            needed = list(dict.fromkeys(positive.get('assertion_ids', []) + needed))
        if case.get('platforms') and host not in [os_name.replace("windows-interactive", "windows") for os_name in case['platforms']]:
            results[cid] = dict(case_id=cid, polarity=case['polarity'], group_id=case['group_id'],
                                scope='derived-control', gate_mocked=False, status='not_run', evidence=[],
                                observed='Requires the specified host: ' + ', '.join(case['platforms']))
            continue
        needed.extend(case.get('host_assertion_ids',{}).get(host,[]))
        verdict = derive_composite(needed, raw)
        results[cid] = dict(case_id=cid, polarity=case['polarity'], group_id=case['group_id'],
                            scope='derived-control', gate_mocked=False,
                            observed={k: v for k, v in verdict.items() if k != 'evidence'},
                            evidence=verdict['evidence'], status=verdict['status'])
        if host == 'windows' and ('windows-interactive' in case['platforms'] or any(i.startswith('RK-CONSOLE-') for i in needed)):
            witnesses = [i for i in needed if i.startswith('RK-CONSOLE-')]
            results[cid]['interactive_host_witness'] = bool(witnesses) and all(
                results.get(i,{}).get('interactive_host_witness') is True for i in witnesses)
