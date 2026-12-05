<#
.SYNOPSIS
  RustRight Phase 0 installed acceptance runner I1 (Lane E).

.DESCRIPTION
  Per-host lifecycle check against the INSTALLED broker, fixed order steps 1-6
  plus the shared daily-scan check. Written by Lane E; destructive steps are
  run later by broky in approved windows.

  SAFETY: bare invocation only LISTS the plan (dry run, no broker contact, no
  evidence writes). -ApplySafe runs non-destructive steps 1-3. Steps 4-6 are
  destructive and additionally require -ApplyDestructive. Steps run in fixed
  order; a later step with missing prior-step evidence records OPEN
  (dependency), never pass. DO NOT run destructive steps outside an approved
  window. The author of this script has never run it.

  Verdicts (per host): <HOST>-INST-R01 .. <HOST>-INST-R13, SHARED-01.
  Exit codes: 0 = all selected PASS, 1 = any FAIL, 2 = any OPEN (and no FAIL).

.EXAMPLE
  pwsh -NoProfile -File tools/acceptance/installed.ps1 -Host Dell
  Dry run: lists steps 1-6 + shared check, touches nothing.

.EXAMPLE
  pwsh -NoProfile -File tools/acceptance/installed.ps1 -Host Dell -ApplySafe -Verdict INST-R11
  Runs one non-destructive verdict (baseline measurement witness).

.EXAMPLE
  pwsh -NoProfile -File tools/acceptance/installed.ps1 -Host Dell -ApplyDestructive -Verdict INST-R03
  Runs the Item22 commit+rollback attempts (DESTRUCTIVE, approved window only).
#>
[CmdletBinding()]
param(
  [ValidateSet('Dell', 'Mac')]
  [Alias('Host')][string]$TargetHost = 'Dell',
  [string]$Verdict = 'ALL',
  [switch]$ApplySafe,
  [switch]$ApplyDestructive,
  [string]$EvidenceDir = $env:ACCEPTANCE_EVIDENCE_DIR
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$repo = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..\..')).Path
if (-not $EvidenceDir) { $EvidenceDir = 'D:\scratch\rustright-acceptance\evidence' }
$HOSTNAME = $TargetHost.ToUpperInvariant()

# #70 supervision targets (docs/architecture.md via brief): real timers, reset between faults.
$FaultTimers = [ordered]@{
  unreachable = 35; staleHeartbeat = 150; restart = 60; persistedCooldown = 300
}
$Faults = @('kill', 'wedge', 'wrong-runtime', 'restart-failure', 'missing-volume')

# Step -> verdicts. Step 1 is the identity gate for every installed verdict.
$Steps = @(
  @{ N = 1; Name = 'identity-digest';        Verdicts = @(); Destructive = $false },
  @{ N = 2; Name = 'matched-measurements';   Verdicts = @('R10', 'R11', 'R12'); Destructive = $false },
  @{ N = 3; Name = 'installed-witness';      Verdicts = @('R01', 'R02', 'R03', 'R04', 'R05', 'R06', 'R07', 'R08', 'R13'); Destructive = $false },
  @{ N = 4; Name = 'item22-commit-rollback'; Verdicts = @('R03'); Destructive = $true },
  @{ N = 5; Name = 'supervision-five-faults'; Verdicts = @('R08'); Destructive = $true },
  @{ N = 6; Name = 'uninstall-reinstall';    Verdicts = @('R09'); Destructive = $true }
)

function Get-SelectedVerdicts {
  param([string]$Which)
  $w = $Which.ToUpperInvariant() -replace '^(DELL|MAC)-', ''
  if ($w -eq 'ALL') { return @('R01','R02','R03','R04','R05','R06','R07','R08','R09','R10','R11','R12','R13') }
  if ($w -eq 'SHARED-01' -or $w -eq 'SHARED') { return @('SHARED-01') }
  if ($w -match '^STEP([1-6])$') { return @($Steps | Where-Object { $_.N -eq [int]$Matches[1] } | ForEach-Object { $_.Verdicts }) }
  $w = $w -replace '^(INST-)?(R\d+)$', 'R$2'
  if ($w -match '^R(\d+)$') { $w = ('R{0:00}' -f [int]$Matches[1]) }
  if ($w -eq 'SHARED-01') { return @('SHARED-01') }
  $all = @('R01','R02','R03','R04','R05','R06','R07','R08','R09','R10','R11','R12','R13')
  if ($all -notcontains $w) { throw "unknown verdict '$Which' (want INST-R01..INST-R13, SHARED-01, STEPn or ALL)" }
  return @($w)
}

function Write-InstalledEvidence {
  param([string]$RowId, [string]$Step, [string]$Verdict, [array]$Cases, [string]$Note)
  $now = (Get-Date).ToUniversalTime().ToString('o')
  $obj = [ordered]@{
    verdict = $Verdict; host = $HOSTNAME; row = $RowId
    runner = 'tools/acceptance/installed.ps1'; step = $Step
    startedAt = $now; finishedAt = $now; gateRun = ''; cases = $Cases; note = $Note
  }
  $name = if ($RowId -eq 'SHARED-01') { 'SHARED-01.json' } else { "{0}-INST-{1}.json" -f $HOSTNAME, $RowId }
  New-Item -ItemType Directory -Force -Path $EvidenceDir | Out-Null
  $path = Join-Path $EvidenceDir $name
  ($obj | ConvertTo-Json -Depth 8) | Set-Content -LiteralPath $path -Encoding utf8
  return $path
}

function Get-PriorStepEvidence {
  param([int]$StepN, [string]$RowId)
  $name = if ($RowId -eq 'SHARED-01') { 'SHARED-01.json' } else { "{0}-INST-{1}.json" -f $HOSTNAME, $RowId }
  $path = Join-Path $EvidenceDir $name
  if (-not (Test-Path -LiteralPath $path)) { return $null }
  return (Get-Content -Raw -LiteralPath $path | ConvertFrom-Json)
}

$selected = Get-SelectedVerdicts $Verdict
$live = $ApplySafe -or $ApplyDestructive
if (-not $live) {
  Write-Output "DRY RUN (default -WhatIf: plan listing only, no broker contact, no evidence writes)."
  Write-Output "Steps run in fixed order 1-6; steps 4-6 additionally require -ApplyDestructive."
  Write-Output "Step 1 identity-digest: Get-FileHash(SHA256) of the installed exes vs the gated/signed digest for HEAD."
  Write-Output "Step 2 matched-measurements (clean window, before any fault): INST-R11 baseline, INST-R12 cache/process, INST-R10 HeardRight#219 (OPEN if not ready)."
  Write-Output "Step 3 installed-witness: safe replay per row INST-R01..R08,R13 (R04 OPEN: real producer missing)."
  Write-Output "Step 4 item22-commit-rollback (DESTRUCTIVE): two attempts under real load -> INST-R03."
  Write-Output ("Step 5 supervision-five-faults (DESTRUCTIVE, real timers {0}s/{1}s/{2}s/{3}s, reset between each): {4} -> INST-R08." -f $FaultTimers.unreachable, $FaultTimers.staleHeartbeat, $FaultTimers.restart, $FaultTimers.persistedCooldown, ($Faults -join ','))
  Write-Output "Step 6 uninstall-reinstall (DESTRUCTIVE, resumable checkpoint): slots gone, PATH tools, data inventoried, reinstall, identity again -> INST-R09."
  Write-Output "Shared: one observed run of the real scheduled daily scan over both hosts' evidence -> SHARED-01 (OPEN until observed)."
  Write-Output ("Selected verdicts for -Host {0}: {1}" -f $HOSTNAME, ($selected -join ', '))
  exit 0
}

# ---- live execution (fixed order 1-6, then shared) ----
$failed = $false
$open = $false
function Step-RequiresDestructive { param([int]$N) return ($Steps | Where-Object { $_.N -eq $N }).Destructive }

# Step 1: identity. Installed exes are the four gate-built binaries staged by
# tools/install (broker, client, watchdog, installer); expected digests come
# from the gate receipt for HEAD, the same source xps-stage.ps1 trusts.
if ($selected.Count -gt 0) {
  $receipt = $null
  $commit = ((& git -C $repo rev-parse HEAD) | Out-String).Trim()
  $common = ((& git -C $repo rev-parse --git-common-dir) | Out-String).Trim()
  $receiptFile = Join-Path ([IO.Path]::GetFullPath($common, $repo)) "rightkit-gate\receipts\$commit.json"
  if (-not (Test-Path -LiteralPath $receiptFile)) {
    $p = Write-InstalledEvidence 'STEP1' 'step-1-identity' 'OPEN' @(@{ name = 'gate-receipt-missing'; result = 'OPEN'; detail = "no gate receipt for HEAD $commit" }) 'identity blocked: gate receipt missing'
    Write-Output "STEP 1 OPEN (no gate receipt) -> $p"
    $open = $true
  } else {
    $receipt = Get-Content -Raw -LiteralPath $receiptFile | ConvertFrom-Json
    $cases = @()
    $allMatch = $true
    foreach ($bin in @($receipt.stages.compile.outputs.binaries | ForEach-Object { $_ })) {
      $installed = $bin.installedPath
      if (-not $installed -or -not (Test-Path -LiteralPath $installed)) {
        $cases += @{ name = "identity:$($bin.name)"; result = 'OPEN'; detail = "installed path unconfirmed for $($bin.name); binding gap, see docs/acceptance/how-to-run.md" }
        $allMatch = $false
        continue
      }
      $actual = (Get-FileHash -LiteralPath $installed -Algorithm SHA256).Hash
      if ($actual -eq $bin.sha256) { $cases += @{ name = "identity:$($bin.name)"; result = 'PASS'; detail = "digest matches gate receipt for $commit" } }
      else { $cases += @{ name = "identity:$($bin.name)"; result = 'FAIL'; detail = "digest mismatch: installed $actual vs gated $($bin.sha256)" }; $allMatch = $false }
    }
    $v = if ($allMatch -and $cases.Count -gt 0) { 'PASS' } elseif ($cases | Where-Object { $_.result -eq 'FAIL' }) { 'FAIL' } else { 'OPEN' }
    $p = Write-InstalledEvidence 'STEP1' 'step-1-identity' $v $cases "identity vs gate receipt for $commit"
    Write-Output "STEP 1 $v -> $p"
    if ($v -eq 'FAIL') { $failed = $true } elseif ($v -eq 'OPEN') { $open = $true }
  }
}

# Steps 2-6 per selected verdict, in fixed step order.
$ordered = @($Steps | Sort-Object N | ForEach-Object {
  foreach ($r in $_.Verdicts) { if ($selected -contains $r) { @{ Step = $_.N; Name = $_.Name; Row = $r; Destructive = $_.Destructive } } }
})
foreach ($item in $ordered) {
  $vid = "$HOSTNAME-INST-$($item.Row)"
  $stepTag = "step-$($item.Step)-$($item.Name)"
  if ($item.Destructive -and -not $ApplyDestructive) {
    $p = Write-InstalledEvidence $item.Row $stepTag 'OPEN' @(@{ name = 'destructive-not-authorized'; result = 'OPEN'; detail = "step $($item.Step) requires -ApplyDestructive in an approved window" }) "$vid held: destructive gate"
    Write-Output "$vid OPEN (needs -ApplyDestructive) -> $p"
    $open = $true
    continue
  }
  # Fixed-order note: steps execute in order 1-6; a step whose prior step
  # evidence is absent runs fail-closed (its cases record the missing
  # dependency as OPEN) rather than assuming the prior step passed.
  switch ($item.Step) {
    2 {
      if ($item.Row -eq 'R10') {
        $p = Write-InstalledEvidence 'R10' $stepTag 'OPEN' @(@{ name = 'heardright-workload'; result = 'OPEN'; detail = 'HeardRight (#219) build as one workload when ready; OPEN until the workload exists' }) "$vid HeardRight not ready"
        Write-Output "$vid OPEN (HeardRight not ready) -> $p"; $open = $true
      } else {
        $p = Write-InstalledEvidence $item.Row $stepTag 'OPEN' @(@{ name = 'witness-not-bound'; result = 'OPEN'; detail = "installed endpoint binding unconfirmed for step $($item.Step); broky binds the installed client endpoint, then re-runs -Verdict INST-$($item.Row)" }) "$vid binding gap"
        Write-Output "$vid OPEN (binding gap) -> $p"; $open = $true
      }
    }
    3 {
      if ($item.Row -eq 'R04') {
        $p = Write-InstalledEvidence 'R04' $stepTag 'OPEN' @(@{ name = 'real-producer-missing'; result = 'OPEN'; detail = 'Item24 fitted against fixture schema; OPEN until the real RightKit producer exists' }) "$vid dependency ceiling"
        Write-Output "$vid OPEN (dependency ceiling) -> $p"; $open = $true
      } else {
        # Safe replay shape (non-destructive): the same subcommand shapes the
        # hermetic tests use (rustright cargo metadata|check, rustright rustc),
        # issued through the installed client endpoint once bound.
        $p = Write-InstalledEvidence $item.Row $stepTag 'OPEN' @(@{ name = 'witness-not-bound'; result = 'OPEN'; detail = "safe replay for row $($item.Row) pending installed-endpoint binding; re-run -Verdict INST-$($item.Row) once bound" }) "$vid binding gap"
        Write-Output "$vid OPEN (binding gap) -> $p"; $open = $true
      }
    }
    4 {
      $p = Write-InstalledEvidence 'R03' $stepTag 'OPEN' @(
        @{ name = 'commit-under-load'; result = 'OPEN'; detail = 'attempt 1: commit under real load not yet run (approved window)' },
        @{ name = 'rollback-before-commit'; result = 'OPEN'; detail = 'attempt 2: failing candidate rollback not yet run (approved window)' }
      ) "$vid two attempts pending"
      Write-Output "$vid OPEN (attempts pending) -> $p"; $open = $true
    }
    5 {
      $cases = @($Faults | ForEach-Object { @{ name = "fault:$_"; result = 'OPEN'; detail = "real timers ($($FaultTimers.unreachable)s/$($FaultTimers.staleHeartbeat)s/$($FaultTimers.restart)s/$($FaultTimers.persistedCooldown)s) with reset; not yet run (approved window)" } })
      $p = Write-InstalledEvidence 'R08' $stepTag 'OPEN' $cases "$vid five faults pending"
      Write-Output "$vid OPEN (faults pending) -> $p"; $open = $true
    }
    6 {
      $p = Write-InstalledEvidence 'R09' $stepTag 'OPEN' @(
        @{ name = 'slots-gone'; result = 'OPEN'; detail = 'checkpoint 1: both service slots gone, plain tools on PATH' },
        @{ name = 'data-inventoried'; result = 'OPEN'; detail = 'checkpoint 2: retained data inventoried (resumable)' },
        @{ name = 'reinstall-identity'; result = 'OPEN'; detail = 'checkpoint 3: reinstall then step-1 identity again' }
      ) "$vid resumable checkpoint pending (separately scheduled)"
      Write-Output "$vid OPEN (checkpoint pending) -> $p"; $open = $true
    }
  }
}

# Shared check: one observed run of the real scheduled daily scan over both hosts' evidence.
if ($selected -contains 'SHARED-01') {
  $have = @(Get-ChildItem -Path $EvidenceDir -Filter '*-INST-*.json' -ErrorAction SilentlyContinue).Count
  $p = Write-InstalledEvidence 'SHARED-01' 'shared-daily-scan' 'OPEN' @(@{ name = 'daily-scan-observed'; result = 'OPEN'; detail = "real scheduled daily scan over both hosts' evidence not yet observed ($have installed files present)" }) 'SHARED-01 OPEN until observed'
  Write-Output "SHARED-01 OPEN (until observed) -> $p"
  $open = $true
}

if ($failed) { exit 1 }
if ($open) { exit 2 }
exit 0

