# How to run the acceptance runners

No Node is used anywhere here (interface item 25). Both runners are
PowerShell, per host, and every verdict is independently addressable and
restartable with `-Verdict`. Each verdict writes its own evidence JSON under
`$env:ACCEPTANCE_EVIDENCE_DIR` (default
`D:\scratch\rustright-acceptance\evidence`).

Neither runner was executed by its author. The pre-install runner is safe to
run; the installed runner is NOT run except by broky in approved windows.

## Pre-install: [preinstall.ps1](/absolute/D:/Claude/rustright/tools/acceptance/preinstall.ps1)

Hermetic: real broker binary in an isolated root, never a fake broker.
Dispatches through the RightKit gate only (never `cargo` directly), release
profile, from `D:\Claude\rustright`, with `RUST_TEST_THREADS` unset. Gate
evidence goes under `D:\scratch\rustright-acceptance\gate\`.

```powershell
# Dry run: list the plan, touch nothing (default)
pwsh -NoProfile -File tools/acceptance/preinstall.ps1 -Host Dell
# Run everything for this host
pwsh -NoProfile -File tools/acceptance/preinstall.ps1 -Host Dell -Apply
# One verdict (also accepts R01, DELL-PRE-R01, ALL)
pwsh -NoProfile -File tools/acceptance/preinstall.ps1 -Host Dell -Apply -Verdict PRE-R01
```

Exit codes: 0 all PASS, 1 any FAIL, 2 any OPEN (and no FAIL).
A referenced test file that does not exist yet records OPEN (`test-not-written`).
`PRE-R04` records OPEN (fixture schema until the real RightKit producer exists).
`PRE-R09..R12` record OPEN (installed-only rows, no pre-install scenario).

## Installed I1: [installed.ps1](/absolute/D:/Claude/rustright/tools/acceptance/installed.ps1)

Fixed order, each step restartable: 1 identity digest, 2 matched measurements
(clean window, before any fault), 3 per-row installed witness, 4 Item22
commit+rollback (two attempts), 5 #70 five faults (real timers: 35 s
unreachable, 150 s stale heartbeat, 60 s restart, 300 s persisted cooldown;
reset between each), 6 #58 uninstall/reinstall (resumable checkpoint).
Shared daily-scan check: OPEN until one real scheduled run is observed.

```powershell
# Dry run (DEFAULT): list steps 1-6 + shared check, no broker contact, no writes
pwsh -NoProfile -File tools/acceptance/installed.ps1 -Host Dell
# Non-destructive steps 1-3 only
pwsh -NoProfile -File tools/acceptance/installed.ps1 -Host Dell -ApplySafe -Verdict INST-R11
# Destructive steps 4-6: approved window ONLY (broky)
pwsh -NoProfile -File tools/acceptance/installed.ps1 -Host Dell -ApplyDestructive -Verdict INST-R03
# Shared check
pwsh -NoProfile -File tools/acceptance/installed.ps1 -Host Dell -ApplySafe -Verdict SHARED-01
```

`-Verdict` accepts `INST-R01..INST-R13`, `SHARED-01`, `STEP1..STEP6`, `ALL`,
and fully qualified `DELL-INST-R01` / `MAC-INST-R01`. `-Host Dell|Mac`
qualifies the host part of every verdict id.

Step 1 compares `Get-FileHash -Algorithm SHA256` of the installed exes
against the gate receipt for HEAD (same source `tools/install/xps-stage.ps1`
trusts). Steps 2-3 witness/measurements and the installed client endpoint
binding are recorded OPEN (`witness-not-bound` / `binding gap`) until broky
binds the installed endpoint and re-runs the verdict; nothing is invented to
fill the gap. See [verdict-mapping.md](/absolute/D:/Claude/rustright/docs/acceptance/verdict-mapping.md)
for the step-to-verdict table and
[evidence-schema.json](/absolute/D:/Claude/rustright/docs/acceptance/evidence-schema.json)
for the evidence format.
