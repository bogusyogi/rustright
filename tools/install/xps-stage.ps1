<#
Dell install (the XPS): take the broker, client, watchdog and installer binaries from the gate's compile output for HEAD, stage, approve, and write the
cutover script. It never runs Cargo and never compiles. The binaries it installs are the bytes `rightkit-gate --to compile` built for the commit at
HEAD of this checkout (through the broker; outside it only under Adrian's recorded exception, still through the gate): `rustright-install gate-output` finds them
and refuses unless the gate's receipt for HEAD shows check and compile ok and the recorded output still stands. This replaces the hard-coded
xps-cutover-example.ps1 (the Windows twin of mac-local-stage.sh). That check needs no Node; Node is needed only by RightKit's Windows signer (-Signer, sign-windows.mjs).

Run unelevated on the Dell (no step needs elevation: 0edd2b20, ee644df9), from the primary checkout at the commit to install, after `rightkit-gate --to compile` passed there:
  pwsh -NoProfile -NonInteractive -File tools\install\xps-stage.ps1 [-Scratch <dir>]
It opens no window and asks nothing. It writes <Scratch>\activate-<sha7> (the four exes), <Scratch>\src-<sha7> (a clone of HEAD, the cutover's
source checkout) and <Scratch>\xps-cutover-<sha7>.ps1, then stages and approves. The cutover script is a dry run (it prints the drain: line)
until it gets -Apply; -ConfigNext <absolute candidate config file> passes --config-next when the trusted-gate pin changed shape. With -Apply, once the
cutover has committed, the same script rotates the gate's pin of this host's broker (`rustright-install post-cutover after`), as the Mac's does.
The four exes are Authenticode signed (Azure Artifact Signing, through RightKit's sign-windows.mjs, -Signer) after the gate check and before the stage:
the installer refuses a Windows broker without a Valid signature. -SplitControlRoot writes a cutover that runs the split migration (rustright#54): the
control state moves to <LocalAppData>\RustRight\build-control and the runtime to <LocalAppData>\RustRight, where <LocalAppData> is the account's own
(-LocalAppData, default from the account profile, never a redirected LOCALAPPDATA).
-MigrateManagedRoots writes a cutover that runs the managed-roots migration (Adrian, 2026-11-04): the broker's and the installer's entries are renamed from
D:\.rightkit-managed to D:\.rustright (RightKit's snapshots, trusted-gates, pins and the rest stay), and D:\.rightkit-managed\agent-bin is left as a junction to
the new agent-bin. A junction made by a non-elevated process is untrusted by RedirectionGuard (rustright#9), so run THAT cutover script from an elevated shell.
Run it before -SplitControlRoot. The script follows the layout the host has: D:\.rustright once its build-control exists, else D:\.rightkit-managed.
#>
param(
    [string]$Scratch = 'D:\scratch\rustright-install',
    [string]$Signer = 'D:\Claude\rightkit\packages\release\sign-windows.mjs',
    [switch]$SplitControlRoot,
    [switch]$MigrateManagedRoots,
    [string]$LocalAppData = ''
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$repo = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..\..')).Path
$legacyData = 'D:\.rightkit-managed'   # RightKit's gate root since the managed-roots migration; the broker's data root before it
$newData = 'D:\.rustright'             # the broker's data root (managed-roots contract), and the runtime root
# The control root, which is also the external root, is the one the host has: .rustright once its build-control exists (or on a host with neither), else .rightkit-managed.
if ((Test-Path -LiteralPath (Join-Path $newData 'build-control')) -or -not (Test-Path -LiteralPath (Join-Path $legacyData 'rightkit-build-control'))) { $C = $newData } else { $C = $legacyData }
$R = $newData                          # the runtime root: final path, apart from the control root

# A native command's exit status is not an error to PowerShell: every call below checks it.
function Invoke-Checked {
    param([Parameter(Mandatory = $true)][string]$File, [string[]]$Arguments = @())
    & $File @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$File exited $LASTEXITCODE" }
}
function Get-Lines {
    param([Parameter(Mandatory = $true)][string]$File, [string[]]$Arguments = @())
    $lines = @(& $File @Arguments)
    if ($LASTEXITCODE -ne 0) { throw "$File exited $LASTEXITCODE" }
    $lines
}
function Get-GateValue {
    param([string[]]$Lines, [string]$Key)
    foreach ($line in $Lines) {
        if ($line.StartsWith("$Key=", [StringComparison]::Ordinal)) { return $line.Substring($Key.Length + 1) }
    }
    throw "gate-output reported no $Key"
}
# The installer that runs the gate check. Nothing is installed yet on a first run, so it is the one in the gate's compile output for HEAD, which the receipt names;
# gate-output then proves that file against the receipt like the other three exes, and everything signed comes from its copy. $env:RUSTRIGHT_INSTALL names another
# rustright-install (an earlier verified install) to run the check instead.
function Get-GateChecker {
    param([string]$Repo, [string]$Commit)
    if ($env:RUSTRIGHT_INSTALL) { return $env:RUSTRIGHT_INSTALL }
    $common = @(Get-Lines 'git' @('-C', $Repo, 'rev-parse', '--git-common-dir'))[0].Trim()
    $receiptFile = Join-Path ([IO.Path]::GetFullPath($common, $Repo)) "rightkit-gate\receipts\$Commit.json"
    $receipt = Get-Content -Raw -LiteralPath $receiptFile | ConvertFrom-Json
    $row = @($receipt.stages.compile.outputs.binaries | Where-Object { $_.name -eq 'rustright-install.exe' })[0]
    Join-Path $row.dir $row.path
}
function ConvertTo-Literal {
    param([string]$Text)
    "'" + $Text.Replace("'", "''") + "'"
}

# What is installed is the commit at HEAD: the gate builds a commit's snapshot, so uncommitted changes in this checkout never enter a build.
$commit = @(Get-Lines 'git' @('-C', $repo, 'rev-parse', 'HEAD'))[0].Trim()
if ($commit -notmatch '^[0-9a-f]{40}$') { throw "HEAD of $repo is not a commit id: $commit" }
$sh = $commit.Substring(0, 7)
$version = "rustright-$sh"

# RightKit's Windows signer is a Node script: the one thing here that still needs node.
$nodeCommand = Get-Command node -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $nodeCommand) { throw 'node is not on PATH; RightKit''s Windows signer (sign-windows.mjs) needs it' }
$node = $nodeCommand.Source

New-Item -ItemType Directory -Force -Path $Scratch | Out-Null
$Scratch = (Resolve-Path -LiteralPath $Scratch).Path
$d = Join-Path $Scratch "activate-$sh"
$dNew = Join-Path $Scratch "activate-$sh.new"
$src = Join-Path $Scratch "src-$sh"
foreach ($owned in @($d, $dNew, $src)) {
    if (-not $owned.StartsWith($Scratch, [StringComparison]::OrdinalIgnoreCase)) { throw "$owned is outside $Scratch" }
}
if (Test-Path -LiteralPath $dNew) { Remove-Item -LiteralPath $dNew -Recurse -Force }

# The gate's compile output for HEAD, checked against its receipt and copied out, so later writes to the output cannot change what is installed.
# It lands in the activation folder only after it is proved, so a refusal leaves an earlier activation folder of this commit as it was.
$names = @('rustright-broker', 'rustright', 'rustright-watchdog', 'rustright-install')
try {
    $checker = Get-GateChecker $repo $commit
    if (-not (Test-Path -LiteralPath $checker -PathType Leaf)) { throw "$checker is not a file" }
    $gate = @(Get-Lines $checker @('gate-output', '--repo', $repo, '--bins', ($names -join ','), '--copy-to', $dNew))
}
catch {
    throw "no gate compile output vouched for HEAD ${sh}: run rightkit-gate --to compile in $repo, then rerun this ($_)"
}
if ((Get-GateValue $gate 'commit') -ne $commit) { throw "gate-output vouched for another commit than HEAD $commit" }
if (Test-Path -LiteralPath $d) { Remove-Item -LiteralPath $d -Recurse -Force }
Move-Item -LiteralPath $dNew -Destination $d
foreach ($name in $names) {
    $want = Get-GateValue $gate "sha256.$name"
    $got = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $d "$name.exe")).Hash.ToLowerInvariant()
    if ($got -ne $want) { throw "$name.exe in $d is not the gate's compiled bytes (sha256 $got, gate $want)" }
}
$broker = Join-Path $d 'rustright-broker.exe'
$client = Join-Path $d 'rustright.exe'
$watchdog = Join-Path $d 'rustright-watchdog.exe'
$ri = Join-Path $d 'rustright-install.exe'
"gate compile: receipt=$(Get-GateValue $gate 'receipt') executor=$(Get-GateValue $gate 'executor') exception=$(Get-GateValue $gate 'exception') outputs=$(Get-GateValue $gate 'outputs.digest')"
"gate compile: rustright-broker=$(Get-GateValue $gate 'sha256.rustright-broker') rustright=$(Get-GateValue $gate 'sha256.rustright') rustright-watchdog=$(Get-GateValue $gate 'sha256.rustright-watchdog') rustright-install=$(Get-GateValue $gate 'sha256.rustright-install')"

# Sign the proved bytes, then check each signature: a Windows broker without a Valid Authenticode signature is refused by the stage.
if (-not (Test-Path -LiteralPath $Signer)) { throw "the Windows signer $Signer is missing" }
$signed = @($broker, $client, $watchdog, $ri)
foreach ($file in $signed) { Set-ItemProperty -LiteralPath $file -Name IsReadOnly -Value $false }
Invoke-Checked $node (@($Signer) + $signed)
foreach ($file in $signed) {
    $signature = Get-AuthenticodeSignature -LiteralPath $file
    if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notlike 'CN=Damned Ventures LLC,*') { throw "$file is not validly signed by Damned Ventures LLC (status $($signature.Status), signer $($signature.SignerCertificate.Subject))" }
}
$bs = (Get-FileHash -Algorithm SHA256 -LiteralPath $broker).Hash.ToLowerInvariant()
$cs = (Get-FileHash -Algorithm SHA256 -LiteralPath $client).Hash.ToLowerInvariant()
$ws = (Get-FileHash -Algorithm SHA256 -LiteralPath $watchdog).Hash.ToLowerInvariant()
"signed: rustright-broker=$bs rustright=$cs rustright-watchdog=$ws rustright-install=$((Get-FileHash -Algorithm SHA256 -LiteralPath $ri).Hash.ToLowerInvariant())"

# The cutover's source checkout: a clone of exactly HEAD, so the primary checkout moving on does not move what the cutover reads.
if (Test-Path -LiteralPath $src) { Remove-Item -LiteralPath $src -Recurse -Force }
# Its own core.autocrlf=false: the files are the commit's bytes, so the installer's git (run with a cleared environment, without the
# user's global autocrlf=true) sees the same clean tree as this one.
Invoke-Checked 'git' @('clone', '-q', '--no-checkout', '-c', 'core.autocrlf=false', $repo, $src)
# origin/main of the clone is the primary checkout's own origin/main (what reached GitHub), never its local main branch, which may lag.
Invoke-Checked 'git' @('-C', $src, 'fetch', '-q', $repo, '+refs/remotes/origin/main:refs/remotes/origin/main')
Invoke-Checked 'git' @('-C', $src, '-c', 'advice.detachedHead=false', 'checkout', '-q', $commit)
$srcHead = @(Get-Lines 'git' @('-C', $src, 'rev-parse', 'HEAD'))[0].Trim()
if ($srcHead -ne $commit) { throw "the source clone is at $srcHead, not $commit" }

Invoke-Checked $ri @('stage', '--platform', 'windows', '--control-root', $C, '--broker-binary', $broker, '--client-binary', $client, '--watchdog-binary', $watchdog, '--broker-sha256', $bs, '--client-sha256', $cs, '--watchdog-sha256', $ws, '--commit', $commit, '--source-checkout', $src, '--version', $version, '--apply')
$staged = Join-Path $R 'runtime.next'
# The host has two broker entries that alternate between cutovers (interface item 22). The live runtime's manifest names the one it runs now; the cutover
# is aimed at it (the installer takes either entry of the pair and starts a handover under the other).
$liveEntry = 'RustRightBroker'
$liveManifest = Join-Path $R 'runtime\runtime-manifest.json'
if (Test-Path -LiteralPath $liveManifest) {
    # An older manifest has no liveEntry: Set-StrictMode would refuse the bare property read.
    $named = (Get-Content -Raw -LiteralPath $liveManifest | ConvertFrom-Json).PSObject.Properties['liveEntry']
    if ($named -and $named.Value) { $liveEntry = $named.Value }
}
"staged=$staged"
$approvedAt = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ss.000Z', [Globalization.CultureInfo]::InvariantCulture)
Invoke-Checked $ri @('approve', '--platform', 'windows', '--control-root', $C, '--staged', $staged, '--commit', $commit, '--approved-by', "$env:USERNAME ran tools/install/xps-stage.ps1 for $version", '--approved-at', $approvedAt, '--apply')

$template = @'
# Cutover of the gate-compiled build @@VERSION@@ (commit @@COMMIT@@), written by xps-stage.ps1. Without -Apply it is a dry run that prints the drain: line.
# -ConfigNext <absolute candidate config file> passes --config-next when the trusted-gate pin changed shape.
param([switch]$Apply, [string]$ConfigNext = '')
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$cutover = @('cutover', '--platform', 'win32', '--control-root', @@CONTROL@@, '--config', @@CONFIG@@, '--external-root', @@C@@, '--source-revision', @@COMMIT_LITERAL@@, '--source-checkout', @@SRC@@, '--version', @@VERSION_LITERAL@@, '--task-name', @@LIVE_ENTRY@@, '--endpoint', '\\.\pipe\rustright-broker', '--health-workspace', 'D:\Claude\cutright', '--broker-binary', @@BROKER@@, '--client-binary', @@CLIENT@@, '--watchdog-binary', @@WATCHDOG@@, '--broker-sha256', @@BS@@, '--client-sha256', @@CS@@, '--watchdog-sha256', @@WS@@, '--drain-timeout-ms', '600000', '--agent-bin', @@AGENT_BIN@@)
$cutover += @(@@SPLIT@@)
if ($ConfigNext) { $cutover += @('--config-next', $ConfigNext) }
if ($Apply) { $cutover += '--apply' }
& @@RI@@ @cutover
$rc = $LASTEXITCODE
"EXIT=$rc"
if ($rc -ne 0 -or -not $Apply) { exit $rc }
# The cutover committed. The gate's pin of this host's broker is rotated here, in the same script, as the Mac's cutover script does: left to a second
# command it was skipped after the Mac cutovers of 2026-11-03 and 2026-11-09, and every gate refused the new broker's receipts meanwhile. Exit 5 is a
# rotated pin plus a list of snapshot leases whose process is gone: a report, judged by hand. Any other failure exits 7: the broker IS installed, only
# the pin is not rotated; run the printed command, never the cutover again.
$after = @('post-cutover', 'after', '--platform', 'win32', '--data-root', @@GATE_ROOT@@, '--lease-root', @@C@@, '--control-root', @@CONTROL@@, '--apply')
& @@RI@@ @after
$prc = $LASTEXITCODE
"POST_CUTOVER_EXIT=$prc"
if ($prc -eq 0 -or $prc -eq 5) { exit 0 }
[Console]::Error.WriteLine("cutover committed and the new broker is installed; the gate's broker pin was NOT rotated (post-cutover exit $prc). Rerun only this: & " + @@RI@@ + ' ' + ($after -join ' '))
exit 7
'@
# The split migration's new roots are under the account's own LocalAppData: the known folder, never a LOCALAPPDATA a launcher redirected.
$split = ''
$controlRoot = $C
$externalRoot = $C
$configPath = Join-Path $C 'config.json'
$agentBin = Join-Path $C 'agent-bin'
if ($MigrateManagedRoots) {
    if ($SplitControlRoot) { throw '-MigrateManagedRoots and -SplitControlRoot are separate migrations; run one cutover for each (the data roots first)' }
    # The roots named are the NEW ones; the approval and the old config stay where they are (the old root) until the cutover moves them.
    $externalRoot = $newData
    $controlRoot = $newData
    $configPath = Join-Path $newData 'config.json'
    $agentBin = Join-Path $newData 'agent-bin'
    $split = "'--migrate-managed-roots'"
    "managed-roots migration: $legacyData -> $newData (RightKit's data stays; $legacyData\agent-bin becomes a junction, so run the cutover script from an elevated shell)"
}
if ($SplitControlRoot) {
    # The profile path the system records for this account's SID: environment variables can be redirected, this cannot.
    $sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $profilePath = (Get-ItemProperty -LiteralPath "HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\$sid").ProfileImagePath
    $profileLocal = Join-Path $profilePath 'AppData\Local'
    if (-not $LocalAppData) { $LocalAppData = $profileLocal }
    if (-not $LocalAppData.Equals($profileLocal, [StringComparison]::OrdinalIgnoreCase)) { throw "LocalAppData $LocalAppData is not the account's own $profileLocal; pass -LocalAppData" }
    $controlRoot = Join-Path $LocalAppData 'RustRight\build-control'
    $split = "'--split-control-root', '--runtime-root', $(ConvertTo-Literal (Join-Path $LocalAppData 'RustRight')), '--legacy-runtime-root', $(ConvertTo-Literal $R)"
    "split: control=$controlRoot runtime=$(Join-Path $LocalAppData 'RustRight')"
}
$tokens = [ordered]@{
    '@@CONTROL@@'         = ConvertTo-Literal $controlRoot
    '@@GATE_ROOT@@'       = ConvertTo-Literal $legacyData
    '@@SPLIT@@'           = $split
    '@@VERSION@@'         = $version
    '@@COMMIT@@'          = $commit
    '@@C@@'               = ConvertTo-Literal $externalRoot
    '@@CONFIG@@'          = ConvertTo-Literal $configPath
    '@@COMMIT_LITERAL@@'  = ConvertTo-Literal $commit
    '@@SRC@@'             = ConvertTo-Literal $src
    '@@VERSION_LITERAL@@' = ConvertTo-Literal $version
    '@@BROKER@@'          = ConvertTo-Literal $broker
    '@@CLIENT@@'          = ConvertTo-Literal $client
    '@@WATCHDOG@@'        = ConvertTo-Literal $watchdog
    '@@BS@@'              = ConvertTo-Literal $bs
    '@@CS@@'              = ConvertTo-Literal $cs
    '@@WS@@'              = ConvertTo-Literal $ws
    '@@AGENT_BIN@@'       = ConvertTo-Literal $agentBin
    '@@RI@@'              = ConvertTo-Literal $ri
    '@@LIVE_ENTRY@@'      = ConvertTo-Literal $liveEntry
}
$cutoverText = $template
foreach ($key in $tokens.Keys) { $cutoverText = $cutoverText.Replace($key, [string]$tokens[$key]) }
if ($cutoverText.Contains('@@')) { throw 'the cutover script template has an unfilled token' }
$cutoverFile = Join-Path $Scratch "xps-cutover-$sh.ps1"
Set-Content -LiteralPath $cutoverFile -Value $cutoverText -Encoding UTF8
"cutover=$cutoverFile"
