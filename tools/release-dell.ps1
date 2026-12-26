# The Dell's half of tools/release-local.mjs. Copied to the Dell and run by the driver; never run by hand.
#   release-dell.ps1 prep     -Sha <40 hex> -RightKit <40 hex>   bring the Dell's RightKit to the Mac's commit, cut a worktree of
#                                                                the commit in a fresh temp folder; print the folder
#   release-dell.ps1 finalize -Dir <folder>   Authenticode-sign gate.exe, then direct-release finalize
#   release-dell.ps1 clean    -Dir <folder>   remove the worktree and the folder
param(
  [Parameter(Mandatory = $true, Position = 0)][ValidateSet('prep', 'finalize', 'clean')][string]$Action,
  [string]$Sha,
  [string]$RightKit,
  [string]$Dir,
  [string]$Repo = 'D:\Claude\rustright',
  [string]$ReleaseDir = 'D:\Claude\rightkit\packages\release'
)
$ErrorActionPreference = 'Stop'
$nvmRoot = "$env:LOCALAPPDATA\nvm"
if (-not (Test-Path -LiteralPath $nvmRoot)) { throw "no nvm folder at $nvmRoot: install Node with nvm for Windows, then run this again" }
# Versions are sorted as numbers: as text, v9 would beat v22 (P236, 26 December 2026).
$nvm = Get-ChildItem -LiteralPath $nvmRoot -Directory | Where-Object { $_.Name -match '^v\d+\.\d+\.\d+$' } | Sort-Object { [version]($_.Name.Substring(1)) } -Descending | Select-Object -First 1
if (-not $nvm) { throw "no Node version folder under $nvmRoot" }
$env:Path = $nvm.FullName + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')

function Run([string]$what, [scriptblock]$command) {
  & $command
  if ($LASTEXITCODE -ne 0) { throw "$what failed: $LASTEXITCODE" }
}

switch ($Action) {
  'prep' {
    if ($Sha -notmatch '^[0-9a-f]{40}$' -or $RightKit -notmatch '^[0-9a-f]{40}$') { throw 'prep needs -Sha and -RightKit <40 hex>' }
    # The signer must be the Mac's RightKit: an older one (before 0.6.109) runs az inside this SSH logon, which has no Azure token,
    # and fails with SIGN_WINDOWS_TOKEN_UNAVAILABLE. A newer one runs az in the desktop session, where the token is. No az login is needed.
    $rk = Split-Path (Split-Path $ReleaseDir)
    if ((git -C $rk rev-parse HEAD) -ne $RightKit) {
      Run 'git fetch rightkit' { git -C $rk fetch -q origin }
      if (git -C $rk status --porcelain) { throw "$rk has local changes; it must be at RightKit $RightKit, the Mac's, to sign" }
      Run 'git merge rightkit' { git -C $rk merge -q --ff-only $RightKit }
    }
    $folder = Join-Path ([IO.Path]::GetTempPath()) ('rr-release-' + $Sha.Substring(0, 12))
    if (Test-Path $folder) { Remove-Item -Recurse -Force $folder }
    New-Item -ItemType Directory -Force -Path $folder | Out-Null
    Run 'git fetch' { git -C $Repo fetch -q origin main }
    # A worktree, not the main folder: finalize needs a git checkout of the app root whose HEAD is the commit and whose tree is clean
    # (@rightkit/release direct-release-command.mjs, finalizeDirectRelease), and the main folder may be busy with a build.
    Run 'git worktree add' { git -C $Repo worktree add -q --detach "$folder\src" $Sha }
    foreach ($target in 'macos-arm64', 'macos-x86_64', 'linux-x86_64', 'linux-arm64', 'windows-x86_64') {
      New-Item -ItemType Directory -Force -Path "$folder\src\dist\native\$target\bin" | Out-Null
    }
    New-Item -ItemType Directory -Force -Path "$folder\src\dist\archives" | Out-Null
    Write-Output $folder
  }
  'finalize' {
    if (-not $Dir) { throw 'finalize needs -Dir' }
    Set-Location "$Dir\src"
    Run 'sign-windows' { node "$ReleaseDir\sign-windows.mjs" 'dist\native\windows-x86_64\bin\gate.exe' }
    Run 'direct-release finalize' { node "$ReleaseDir\direct-release-command.mjs" finalize --config right-release.config.mjs }
  }
  'clean' {
    if (-not $Dir) { throw 'clean needs -Dir' }
    if (Test-Path "$Dir\src") { git -C $Repo worktree remove --force "$Dir\src" }
    if (Test-Path $Dir) { Remove-Item -Recurse -Force $Dir }
  }
}
