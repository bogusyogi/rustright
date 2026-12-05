<#
.SYNOPSIS
  Applies or undoes the harness-level C: block (rustright#93). Run elevated.

.DESCRIPTION
  -Apply  : (a) labels the D: work roots Low integrity (existing files included), recording each previous level;
            (b) merges the deny-c-writes PreToolUse hook into the Claude and Codex settings (backup first, other
                hooks untouched);
            (c) points the Claude and Codex desktop shortcuts and Start-menu entries at
                rustright-agent-launch (backup of every .lnk first).
  -Undo   : puts all three back from D:\agent-env\harness-before.json and the backups it names.
  -WhatIf : prints what would happen and changes nothing. This is the DEFAULT when neither -Apply nor -Undo is given.

  Nothing here touches C: ACLs. The Low label is on the D: roots only; the Low token on the launcher is what
  makes C: unwritable for the agent.
#>
[CmdletBinding()]
param(
  [switch]$Apply,
  [switch]$Undo,
  [switch]$WhatIf,
  [string]$LauncherExe = 'D:\.rustright\bin\rustright-agent-launch.exe',
  [string]$EnvMapFile = 'D:\agent-env\agent-env-map.json',
  [string]$StateDir = 'D:\agent-env',
  # The agent user's profile. If this script is elevated under a different account, pass the agent's profile.
  [string]$UserProfilePath = $env:USERPROFILE,
  [string]$ClaudeSettings,
  [string]$CodexHooksFile,
  [string[]]$Roots = @('D:\Claude', 'D:\agent-cache', 'D:\.dev-cache', 'D:\agent-home', 'D:\scratch', 'D:\.rightkit-managed', 'D:\.rustright'),
  [string[]]$ShortcutNames = @('Claude*', 'Codex*')
)

Set-StrictMode -Version 2
$ErrorActionPreference = 'Stop'

if ($Apply -and $Undo) { throw 'Choose one of -Apply or -Undo.' }
$dry = $WhatIf -or -not ($Apply -or $Undo)
$mode = if ($Undo) { 'Undo' } else { 'Apply' }

$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $dry -and -not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  throw 'apply-harness-block.ps1 must be run elevated (Run as administrator). Refusing.'
}

$manifestPath = Join-Path $StateDir 'harness-before.json'
$backupRoot = Join-Path $StateDir 'harness-backup'
$hookDir = Join-Path $StateDir 'hooks'
$hookTarget = Join-Path $hookDir 'deny-c-writes.mjs'
$hookSource = Join-Path $PSScriptRoot 'deny-c-writes.mjs'
$hookMarker = 'deny-c-writes.mjs'
$hookMatcher = 'Write|Edit|MultiEdit|NotebookEdit|Bash|PowerShell|apply_patch'

if (-not $ClaudeSettings) {
  $claudeDir = if ($env:CLAUDE_CONFIG_DIR) { $env:CLAUDE_CONFIG_DIR } else { Join-Path $UserProfilePath '.claude' }
  $ClaudeSettings = Join-Path $claudeDir 'settings.json'
}
if (-not $CodexHooksFile) {
  $codexDir = if ($env:CODEX_HOME) { $env:CODEX_HOME } else { Join-Path $UserProfilePath '.codex' }
  $CodexHooksFile = Join-Path $codexDir 'hooks.json'
}

function Say([string]$text) { Write-Host $text }
function Act([string]$description, [scriptblock]$action) {
  if ($dry) { Say "WHATIF: $description" } else { Say "DO:     $description"; & $action }
}

function Read-Manifest {
  if (Test-Path -LiteralPath $manifestPath) {
    return Get-Content -LiteralPath $manifestPath -Raw | ConvertFrom-Json
  }
  return [pscustomobject]@{ schema = 'rustright.harness-before.v1'; created = (Get-Date).ToString('o'); labels = @(); settings = @(); shortcuts = @() }
}
function Save-Manifest($manifest) {
  New-Item -ItemType Directory -Force -Path $StateDir | Out-Null
  $manifest | ConvertTo-Json -Depth 20 | Set-Content -LiteralPath $manifestPath -Encoding UTF8
}

# ---- (a) integrity labels -------------------------------------------------------------------------------------
function Get-IntegrityLevel([string]$dir) {
  # icacls prints e.g. "Mandatory Label\Low Mandatory Level:(OI)(CI)(NW)". No such line means the default (Medium).
  $text = (& icacls.exe $dir 2>&1) -join "`n"
  if ($text -match 'Mandatory Label\\(Low|Medium|High) Mandatory Level') { return $Matches[1].ToLowerInvariant() }
  return 'none'
}

function Invoke-Labels($manifest) {
  if ($Apply) {
    foreach ($root in $Roots) {
      if (-not (Test-Path -LiteralPath $root)) { Say "SKIP:   $root does not exist"; continue }
      $before = Get-IntegrityLevel $root
      $already = @($manifest.labels | Where-Object { $_.path -eq $root })
      if (-not $already) {
        $manifest.labels = @($manifest.labels) + [pscustomobject]@{ path = $root; before = $before }
        Say "NOTE:   $root previous integrity level: $before"
      }
      # /T applies to existing files and folders too: without it, files already there stay Medium and a Low
      # process could not write them (no-write-up), so the agent would be locked out of its own work.
      Act "icacls `"$root`" /setintegritylevel (OI)(CI)low /T /C /Q" {
        & icacls.exe $root /setintegritylevel '(OI)(CI)low' /T /C /Q | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "icacls failed on $root (exit $LASTEXITCODE)" }
      }
    }
    if (-not $dry) { Save-Manifest $manifest }
  } else {
    foreach ($entry in @($manifest.labels)) {
      # 'none' (no label) is restored as an explicit Medium label, which behaves identically.
      $level = if ($entry.before -eq 'none') { 'medium' } else { $entry.before }
      if (-not (Test-Path -LiteralPath $entry.path)) { Say "SKIP:   $($entry.path) is gone"; continue }
      Act "icacls `"$($entry.path)`" /setintegritylevel (OI)(CI)$level /T /C /Q" {
        & icacls.exe $entry.path /setintegritylevel "(OI)(CI)$level" /T /C /Q | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "icacls failed on $($entry.path) (exit $LASTEXITCODE)" }
      }
    }
  }
}

# ---- (b) PreToolUse hook --------------------------------------------------------------------------------------
function New-Backup([string]$file) {
  $stamp = (Get-Date).ToString('yyyyMMdd-HHmmss')
  $leaf = ([IO.Path]::GetFileName($file))
  $hash = [BitConverter]::ToString((New-Object Security.Cryptography.SHA1Managed).ComputeHash([Text.Encoding]::UTF8.GetBytes($file))).Replace('-', '').Substring(0, 8)
  $dest = Join-Path $backupRoot "$stamp-$hash-$leaf"
  New-Item -ItemType Directory -Force -Path $backupRoot | Out-Null
  Copy-Item -LiteralPath $file -Destination $dest -Force
  return $dest
}

function Merge-Hook([string]$file, $manifest) {
  $command = "node `"$hookTarget`""
  $entry = [pscustomobject]@{ matcher = $hookMatcher; hooks = @([pscustomobject]@{ type = 'command'; command = $command }) }
  $existed = Test-Path -LiteralPath $file
  $doc = if ($existed) { Get-Content -LiteralPath $file -Raw | ConvertFrom-Json } else { [pscustomobject]@{} }
  if ($existed -and -not $doc) { $doc = [pscustomobject]@{} }
  if (-not ($doc.PSObject.Properties.Name -contains 'hooks')) { $doc | Add-Member -NotePropertyName hooks -NotePropertyValue ([pscustomobject]@{}) }
  if (-not ($doc.hooks.PSObject.Properties.Name -contains 'PreToolUse')) { $doc.hooks | Add-Member -NotePropertyName PreToolUse -NotePropertyValue @() }
  # Keep every other hook; drop only an earlier copy of ours so the merge is idempotent.
  $others = @($doc.hooks.PreToolUse | Where-Object { -not (($_ | ConvertTo-Json -Depth 10 -Compress) -like "*$hookMarker*") })
  $doc.hooks.PreToolUse = @($others) + $entry
  $recorded = @($manifest.settings | Where-Object { $_.path -eq $file })
  Act "merge PreToolUse hook into $file (backup first; $($others.Count) other PreToolUse entries kept)" {
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $file) | Out-Null
    if (-not $recorded) {
      $backup = if ($existed) { New-Backup $file } else { $null }
      $manifest.settings = @($manifest.settings) + [pscustomobject]@{ path = $file; existed = $existed; backup = $backup }
      Save-Manifest $manifest
    }
    $doc | ConvertTo-Json -Depth 20 | Set-Content -LiteralPath $file -Encoding UTF8
  }
}

function Remove-Hook($entryRecord) {
  $file = $entryRecord.path
  if (-not (Test-Path -LiteralPath $file)) { Say "SKIP:   $file is gone"; return }
  Act "remove the deny-c-writes hook from $file (other entries kept; backup $($entryRecord.backup) stays on disk)" {
    $doc = Get-Content -LiteralPath $file -Raw | ConvertFrom-Json
    if ($doc.PSObject.Properties.Name -contains 'hooks' -and $doc.hooks.PSObject.Properties.Name -contains 'PreToolUse') {
      $keep = @($doc.hooks.PreToolUse | Where-Object { -not (($_ | ConvertTo-Json -Depth 10 -Compress) -like "*$hookMarker*") })
      if ($keep.Count) { $doc.hooks.PreToolUse = $keep } else { $doc.hooks.PSObject.Properties.Remove('PreToolUse') }
      if (-not @($doc.hooks.PSObject.Properties).Count) { $doc.PSObject.Properties.Remove('hooks') }
    }
    if (-not @($doc.PSObject.Properties).Count -and -not $entryRecord.existed) { Remove-Item -LiteralPath $file }
    else { $doc | ConvertTo-Json -Depth 20 | Set-Content -LiteralPath $file -Encoding UTF8 }
  }
}

# ---- (c) shortcuts --------------------------------------------------------------------------------------------
function Get-ShortcutFiles {
  $dirs = @(
    [Environment]::GetFolderPath('Desktop'), [Environment]::GetFolderPath('CommonDesktopDirectory'),
    [Environment]::GetFolderPath('Programs'), [Environment]::GetFolderPath('CommonPrograms'),
    (Join-Path $UserProfilePath 'Desktop'),
    (Join-Path $UserProfilePath 'AppData\Roaming\Microsoft\Windows\Start Menu\Programs')
  ) | Where-Object { $_ -and (Test-Path -LiteralPath $_) } | Select-Object -Unique
  foreach ($dir in $dirs) {
    foreach ($pattern in $ShortcutNames) {
      Get-ChildItem -LiteralPath $dir -Filter "$pattern.lnk" -Recurse -File -ErrorAction SilentlyContinue
    }
  }
}

function Update-Shortcuts($manifest) {
  $shell = New-Object -ComObject WScript.Shell
  foreach ($file in (Get-ShortcutFiles | Select-Object -ExpandProperty FullName -Unique)) {
    $link = $shell.CreateShortcut($file)
    $target = $link.TargetPath
    if ($target -ieq $LauncherExe) { Say "SKIP:   $file already uses the launcher"; continue }
    if (-not $target -or $target -match 'explorer\.exe$' -or $link.Arguments -match 'shell:AppsFolder' -or $target -match '\\WindowsApps\\') {
      Say "WARN:   $file starts a packaged (MSIX/Store) app; the launcher cannot give it package identity. Left alone."
      continue
    }
    $recorded = @($manifest.shortcuts | Where-Object { $_.path -eq $file })
    $icon = if ($link.IconLocation -and $link.IconLocation -ne ',0') { $link.IconLocation } else { "$target,0" }
    $newArgs = "--env-map @`"$EnvMapFile`" -- `"$target`" $($link.Arguments)".TrimEnd()
    $before = [pscustomobject]@{ path = $file; backup = $null; targetPath = $target; arguments = $link.Arguments; workingDirectory = $link.WorkingDirectory; iconLocation = $link.IconLocation; windowStyle = $link.WindowStyle }
    Act "shortcut $file : $target -> $LauncherExe (backup first)" {
      if (-not $recorded) {
        $before.backup = New-Backup $file
        $manifest.shortcuts = @($manifest.shortcuts) + $before
        Save-Manifest $manifest
      }
      $link.TargetPath = $LauncherExe
      $link.Arguments = $newArgs
      $link.IconLocation = $icon
      $link.WindowStyle = 7   # minimised: the launcher is a console program and would otherwise flash a window
      $link.Save()
    }
  }
}

function Restore-Shortcuts($manifest) {
  foreach ($entry in @($manifest.shortcuts)) {
    if (-not $entry.backup -or -not (Test-Path -LiteralPath $entry.backup)) { Say "WARN:   no backup for $($entry.path)"; continue }
    Act "restore shortcut $($entry.path) from $($entry.backup)" { Copy-Item -LiteralPath $entry.backup -Destination $entry.path -Force }
  }
}

# ---- main -----------------------------------------------------------------------------------------------------
Say "apply-harness-block: mode=$mode dry-run=$dry"
if ($dry) { Say 'Nothing will be changed. Re-run with -Apply or -Undo (elevated) to act.' }

$manifest = Read-Manifest
foreach ($name in 'labels', 'settings', 'shortcuts') {
  if (-not ($manifest.PSObject.Properties.Name -contains $name)) { $manifest | Add-Member -NotePropertyName $name -NotePropertyValue @() }
}

if ($Apply) {
  if (-not (Test-Path -LiteralPath $LauncherExe)) { throw "Launcher not found at $LauncherExe. Install rustright-agent-launch first (or pass -LauncherExe)." }
  if (-not (Test-Path -LiteralPath $hookSource)) { throw "Hook script missing: $hookSource" }
  if (-not (Get-Command node -ErrorAction SilentlyContinue)) { Say 'WARN:   node is not on PATH; the hook command (node ...) will fail open until it is.' }
  if (-not (Test-Path -LiteralPath $EnvMapFile)) {
    Act "write default env map $EnvMapFile (replace with the right-release disk agent-env output if it differs)" {
      New-Item -ItemType Directory -Force -Path (Split-Path -Parent $EnvMapFile) | Out-Null
      [ordered]@{
        TEMP = 'D:\agent-cache\tmp'; TMP = 'D:\agent-cache\tmp'; XDG_CACHE_HOME = 'D:\agent-cache\xdg'
        PNPM_STORE_DIR = 'D:\agent-cache\pnpm-store'; NUGET_PACKAGES = 'D:\agent-cache\nuget'
      } | ConvertTo-Json | Set-Content -LiteralPath $EnvMapFile -Encoding UTF8
    }
  }
  Invoke-Labels $manifest
  Act "install hook script $hookSource -> $hookTarget" {
    New-Item -ItemType Directory -Force -Path $hookDir | Out-Null
    Copy-Item -LiteralPath $hookSource -Destination $hookTarget -Force
  }
  Merge-Hook $ClaudeSettings $manifest
  Merge-Hook $CodexHooksFile $manifest
  Update-Shortcuts $manifest
  Say 'Done. Restart Claude and Codex from the rewritten shortcuts, then run: right-release disk probe'
} else {
  if (-not (Test-Path -LiteralPath $manifestPath)) { throw "No ${manifestPath}: nothing recorded to undo." }
  Restore-Shortcuts $manifest
  foreach ($entry in @($manifest.settings)) { Remove-Hook $entry }
  Invoke-Labels $manifest
  Say "Done. The manifest and backups stay in place under $StateDir"
}
