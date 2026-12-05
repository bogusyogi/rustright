# Class A for RustRight, Windows: the checks that compile nothing and run no RightKit code. The same checks, in the same
# order, as scripts/class-a.sh. Stops on the first red check. Cargo is the toolchain's own, by absolute path: -CargoPath when the
# caller already knows it (a caller may pass its pinned cargo), otherwise what `rustup which cargo` reports.
# -CargoPath matters inside a candidate build: there `rustup` is RustRight's shim, a request to the live broker, which queues
# behind the build's own quiet lease and never runs (Dell run of 792396fb, 2026-10-30).
param([string]$CargoPath)
$ErrorActionPreference = 'Stop'
# Exit codes decide failure (Check), never progress a native command prints on stderr.
$PSNativeCommandUseErrorActionPreference = $false
$root = Split-Path -Parent $PSScriptRoot
Set-Location -LiteralPath $root
function Step($text) { "== $text" }
function Check($what) { if ($LASTEXITCODE -ne 0) { throw "class-a: $what failed (exit $LASTEXITCODE)" } }

if ($CargoPath) {
  if (-not [IO.Path]::IsPathRooted($CargoPath) -or -not (Test-Path -LiteralPath $CargoPath -PathType Leaf)) { throw "class-a: -CargoPath is not an absolute path to an existing file: $CargoPath" }
  $cargo = $CargoPath
} else {
  $found = rustup which cargo
  if ($LASTEXITCODE -ne 0 -or -not $found) { throw "class-a: rustup which cargo failed (exit $LASTEXITCODE)" }
  $cargo = ([string]$found).Trim()
  if (-not (Test-Path -LiteralPath $cargo -PathType Leaf)) { throw "class-a: rustup gave no cargo: $cargo" }
}
# cargo-deny is a cargo subcommand: it is found beside the toolchain's own cargo.
$env:PATH = (Split-Path -Parent $cargo) + ';' + $env:PATH

Step 'cargo fmt --check'
& $cargo fmt --all -- --check; Check 'cargo fmt --check'

Step 'cargo deny check'
# A host whose cargo-deny is not beside cargo names it (the broker's digest-pinned tool) in RUSTRIGHT_CARGO_DENY.
# Without GIT_DIR/GIT_WORK_TREE/GIT_INDEX_FILE: a snapshot build exports them for the tracked-file check below, and cargo-deny's own
# advisory-database git must not see them.
$gitVars = 'GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE'
# Remove-Item, never SetEnvironmentVariable(name, $null): PowerShell passes $null to a string parameter as "", and GIT_DIR="" breaks git.
$saved = @{}
foreach ($name in $gitVars) { $saved[$name] = [Environment]::GetEnvironmentVariable($name); Remove-Item "Env:$name" -ErrorAction SilentlyContinue }
try {
  if ($env:RUSTRIGHT_CARGO_DENY) { & $env:RUSTRIGHT_CARGO_DENY check } else { & $cargo deny check }; Check 'cargo deny check'
} finally {
  foreach ($name in $gitVars) { if ($null -ne $saved[$name]) { Set-Item "Env:$name" $saved[$name] } }
}

Step 'advisory exceptions: ci/advisory-exceptions.json, deny.toml [advisories].ignore, .cargo/audit.toml ignore'
function Get-Advisories([string[]]$lines) {
  $ids = [regex]::Matches(($lines -join "`n"), 'RUSTSEC-\d{4}-\d{4}') | ForEach-Object { $_.Value } | Sort-Object -Unique
  @($ids) -join ' '
}
# The ignore list under the [advisories] table only (not, say, [licenses.private] ignore = true): from its `ignore =`
# line to the line holding the closing bracket.
function Get-IgnoreIds([string]$path) {
  $inList = $false
  $inAdvisories = $false
  $kept = @()
  foreach ($line in Get-Content -LiteralPath $path) {
    if ($line -match '^\[') { $inAdvisories = $line -match '^\[advisories\]\s*$' }
    if ($inAdvisories -and $line -match '^ignore\s*=') { $inList = $true }
    if ($inList) {
      $kept += $line
      if ($line -match ']') { $inList = $false }
    }
  }
  Get-Advisories $kept
}
$ci = Get-Advisories (Get-Content -LiteralPath 'ci/advisory-exceptions.json' | Where-Object { $_ -notmatch '"_comment"' })
$deny = Get-IgnoreIds 'deny.toml'
$audit = Get-IgnoreIds '.cargo/audit.toml'
if ($ci -ne $deny) { throw "class-a: deny.toml [advisories].ignore differs from ci/advisory-exceptions.json (ci: [$ci], deny: [$deny])" }
if ($ci -ne $audit) { throw "class-a: the .cargo/audit.toml ignore list differs from ci/advisory-exceptions.json (ci: [$ci], audit: [$audit])" }

Step 'gate cache bypass: none in tracked files'
# The check is one bash script shared by every host; Git for Windows provides bash.
bash scripts/check-gate-cache-bypass.sh; Check 'gate cache bypass check'

'class-a: green'
