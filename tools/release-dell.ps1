# The Dell's half of tools/release-local.mjs. Copied to the Dell and run by the driver; never run by hand.
#   release-dell.ps1 prep     -Sha <40 hex>   cut a worktree of the commit in a fresh temp folder; print the folder
#   release-dell.ps1 finalize -Dir <folder>   Authenticode-sign gate.exe, then direct-release finalize
#   release-dell.ps1 clean    -Dir <folder>   remove the worktree and the folder
param(
  [Parameter(Mandatory = $true, Position = 0)][ValidateSet('prep', 'finalize', 'clean')][string]$Action,
  [string]$Sha,
  [string]$Dir,
  [string]$Repo = 'D:\Claude\rustright',
  [string]$ReleaseDir = 'D:\Claude\rightkit\packages\release'
)
$ErrorActionPreference = 'Stop'
$nvm = Get-ChildItem "$env:LOCALAPPDATA\nvm" -Directory | Where-Object { $_.Name -like 'v*' } | Sort-Object Name -Descending | Select-Object -First 1
$env:Path = $nvm.FullName + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')

function Run([string]$what, [scriptblock]$command) {
  & $command
  if ($LASTEXITCODE -ne 0) { throw "$what failed: $LASTEXITCODE" }
}

switch ($Action) {
  'prep' {
    if ($Sha -notmatch '^[0-9a-f]{40}$') { throw 'prep needs -Sha <40 hex>' }
    $folder = Join-Path ([IO.Path]::GetTempPath()) ('rr-release-' + $Sha.Substring(0, 12))
    if (Test-Path $folder) { Remove-Item -Recurse -Force $folder }
    New-Item -ItemType Directory -Force -Path $folder | Out-Null
    Run 'git fetch' { git -C $Repo fetch -q origin main }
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
