# Row-to-verdict mapping (all 53 verdicts)

13 register rows x (pre-install + installed) x 2 hosts (Dell, Mac) + 1 shared
= 53 verdicts. Every verdict writes its own evidence JSON (schema:
[evidence-schema.json](/absolute/D:/Claude/rustright/docs/acceptance/evidence-schema.json))
under `$env:ACCEPTANCE_EVIDENCE_DIR` (default
`D:\scratch\rustright-acceptance\evidence`).

Rows: R01 #226 | R02 #227 | R03 Item22 | R04 Item24 | R05 lease
status+retention | R06 failed-build receipts | R07 #130 | R08 #70 |
R09 #58 | R10 #219 | R11 prod baseline | R12 cache/process comparison |
R13 #93.

File names: `<HOST>-PRE-<Rnn>.json`, `<HOST>-INST-<Rnn>.json`,
`SHARED-01.json`.

## Pre-install (hermetic, via [preinstall.ps1](/absolute/D:/Claude/rustright/tools/acceptance/preinstall.ps1))

| Verdict | Row | Test file (owner lane) | Closes row? |
|---|---|---|---|
| DELL-PRE-R01 / MAC-PRE-R01 | #226 | `crates/rustright-cli/tests/acceptance_h1_226_227.rs` | pre-install half |
| DELL-PRE-R02 / MAC-PRE-R02 | #227 | `crates/rustright-cli/tests/acceptance_h1_226_227.rs` | pre-install half |
| DELL-PRE-R03 / MAC-PRE-R03 | Item22 | `crates/rustright-cli/tests/acceptance_h3.rs` | pre-install half |
| DELL-PRE-R04 / MAC-PRE-R04 | Item24 | `crates/rustright-cli/tests/acceptance_h1_receipts.rs` | OPEN until real RightKit producer |
| DELL-PRE-R05 / MAC-PRE-R05 | lease | `crates/rustright-cli/tests/acceptance_h2.rs` | timing case OPEN (diagnosis prerequisite) |
| DELL-PRE-R06 / MAC-PRE-R06 | failed receipts | `crates/rustright-cli/tests/acceptance_h1_receipts.rs` | pre-install half |
| DELL-PRE-R07 / MAC-PRE-R07 | #130 | `crates/rustright-cli/tests/acceptance_h2.rs` | OPEN if not reproduced |
| DELL-PRE-R08 / MAC-PRE-R08 | #70 | `crates/rustright-cli/tests/acceptance_h3.rs` | pre-install half (scaled timers) |
| DELL-PRE-R09 / MAC-PRE-R09 | #58 | (installed-only, no pre-install scenario) | OPEN |
| DELL-PRE-R10 / MAC-PRE-R10 | #219 | (installed-only) | OPEN |
| DELL-PRE-R11 / MAC-PRE-R11 | baseline | (installed-only) | OPEN |
| DELL-PRE-R12 / MAC-PRE-R12 | cache cmp | (installed-only) | OPEN |
| DELL-PRE-R13 / MAC-PRE-R13 | #93 | `crates/rustright-cli/tests/acceptance_h1_receipts.rs` | pre-install half |

## Installed I1 (via [installed.ps1](/absolute/D:/Claude/rustright/tools/acceptance/installed.ps1), fixed order steps 1-6)

| Verdict | Row | I1 step |
|---|---|---|
| DELL-INST-R01 / MAC-INST-R01 | #226 | 3 witness (+ step 1 identity gate) |
| DELL-INST-R02 / MAC-INST-R02 | #227 | 3 witness |
| DELL-INST-R03 / MAC-INST-R03 | Item22 | 3 witness + 4 commit+rollback (two attempts) |
| DELL-INST-R04 / MAC-INST-R04 | Item24 | 3 witness | OPEN until real producer |
| DELL-INST-R05 / MAC-INST-R05 | lease | 3 witness |
| DELL-INST-R06 / MAC-INST-R06 | failed receipts | 3 witness |
| DELL-INST-R07 / MAC-INST-R07 | #130 | 3 witness |
| DELL-INST-R08 / MAC-INST-R08 | #70 | 3 witness + 5 five faults, real timers |
| DELL-INST-R09 / MAC-INST-R09 | #58 | 6 uninstall/reinstall checkpoint |
| DELL-INST-R10 / MAC-INST-R10 | #219 | 2 measurements | OPEN if HeardRight not ready |
| DELL-INST-R11 / MAC-INST-R11 | baseline | 2 measurements |
| DELL-INST-R12 / MAC-INST-R12 | cache cmp | 2 measurements |
| DELL-INST-R13 / MAC-INST-R13 | #93 | 3 witness |

## Shared

| Verdict | Check |
|---|---|
| SHARED-01 | one observed run of the real scheduled daily scan over both hosts' evidence; OPEN until observed |

Not a verdict: Pulse's Dell build-script env failure is a linked diagnostic only.
