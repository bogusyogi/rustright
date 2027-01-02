# Gate development repair

Only an implicit local development build can change inputs. The repair planner works before the compile lane, under the repository dependency lock. Native tools resolve in staging, then Gate checks the proposed pins, compares checkout identity, applies the selected files with rollback on application errors & opens the effective tree. Normal checks still own admission. Successful edits remain visible for review. Explicit commits, release, packaging, CI & preflight stay immutable.

A public RightKit registry dependency has a supported source and namespace. A sourceless Cargo lock entry is local and must match a workspace member or path graph. A name alone cannot authorize switching from a registry to a path or another source. Existing source restrictions still apply. External Cargo & npm freshness is sampled from local metadata for up to 32 lookups with a 25 ms scan budget. Missing metadata gives no evidence of freshness. External warnings never enter the resolver. Registry failures use up to two retries within the shared deadline. A transient outage cannot authorize a stale pin.

## Rule inventory

RightKit preflight inventory at ef7e9a3e70b3a0687060f936d2eb12ae54f2956a. All original checks remain authoritative.

|Action|Rule|Boundary|
|---|---|---|
|Repair|G08 consumer-locks|Resolve local version drift & missing required edges in discovered Cargo locks. Ignore optional edges. Recheck locks & fetch locked dependencies.|
|Repair|G10 generated-docs|Use only reviewed renderer hashes. Render INDEX & CAPABILITY-MAP from local inventory, PORT-MATRIX Markdown & HTML from committed model. No adoption crawl or model invention.|
|Repair|G38 catalog-current|Copy existing catalog, registry record & repository list. Never approve a new capability or rewrite ownership declarations.|
|Repair|G25 eol-pinned|Restore missing default LF rule only in producer, preserve explicit overrides. Conflicting policy stops. Pure Go formatting requires an explicit gofmt check with named files.|
|Retry then repair|G45 registry-record-fresh|Refresh stale producer registry & its copy for changed crates on known origin/main range. Do not advance timestamp on incomplete results. Repository validation owns actual push range.|
|Version decision|G29 published-manifest-frozen, G34 published-contents-frozen, G39 breaking-version|No unique authorized bump rule supplied. Refuse guessing a version.|
|Stop|G49 packed-includes, G12 file-url, G40 shared-behavior-presentation, G26 tmpdir-realpath, G41 gate-table-twice, G32 release-switch-reads, G35 build-script-scope, G30 lint-waiver-added|Packaging, source or policy changes require review.|
|Stop|G42 node-tests-run, G46 unit-tests-present, G47 regressions-hold, G48 feature-tests-run, G13 qa-platform, G14 test-harness, G15 scenario-skip|No invented coverage, skipped checks or acceptance changes.|
|Stop|G19 ffmpeg-release-escape, G21 speech-link, C3-04 suite-key-literal, C3-14 suite-updater-key, C3-05 engine-record-store, G44 secret-scan, CA-13 layer-reach|No integrity or security waivers.|

The repository-preflight wrapper runs the rules above. Other configured checks remain hard stops on failure. These include manifests, ci-workflow-contracts, ci-script-contracts, ci-release-route-contracts, preflight-secret-scan, chrome-update-stage, ci-gate-start, repository-script-contracts, repository-manifest-contracts, license-contract-files, preflight-offline, build-control-policy-contracts, license-vector-contract, infrastructure-contracts, mesh-ffi-header, vault-sync-worker-packager, desktop-resources-win & desktop-resources-mac. Representative consumer checks include repo-checks, paste-receiver-win, paste-receiver-mac, desktop-inputs-win, desktop-inputs-mac, hub-settings & iphone-core-current. No command is inferred from diagnostics.

## Evidence

Join gate.input.observed by request ID. dependency_change or dependency_conflict carries hashed name & path, ecosystem, cause, old version in basis & target in step when representable. dependency_file & mechanical_file store before/after digests. external_sample, external_crate & external_npm identify partial local evidence. registry_retry, dependency_fetch & repair track attempts, work & decisions. Count outcomes from terminal events independently of repair success.

## CI boundary

CI must qualify exactly the supplied revision. A separate trusted publishing job would need an explicit repository and branch allowlist, a PR head from that same repository, original failure evidence, a reviewed repair plan produced without write credentials & validation of all allowed paths and blob hashes. Reject forks, protected refs, releases, tags, changed heads, conflicts, empty diffs & a second repair in the same chain. Use an atomic expected-head comparison to append one commit. Keep both revisions and requalify the new head. No force push, merge, publication or green result on the original SHA. No credentials, automatic push or hosted writer are provisioned by the local build.
