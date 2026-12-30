# Select the existing physical Node and pnpm installations for Dell OpenSSH.
# Only run from the user's SSH PowerShell profile. Never change machine PATH.
if (-not $env:SSH_CONNECTION) { return }
$ErrorActionPreference = 'Stop'
$prefix = @()
try {
    $nodeLink = Get-Item -LiteralPath $env:NVM_SYMLINK -Force
    $nodeHome = [IO.Path]::GetFullPath($nodeLink.Target, $nodeLink.Parent.FullName)
    if (!$nodeHome.StartsWith("$env:NVM_HOME\", [StringComparison]::OrdinalIgnoreCase) -or
        !(Test-Path -LiteralPath "$nodeHome\node.exe" -PathType Leaf)) { throw 'Invalid NVM target' }
    $prefix += $nodeHome
} catch { Write-Warning "SSH Node lookup failed: $_" }
try {
    $base = Join-Path $env:LOCALAPPDATA 'pnpm'
    $shim = Get-Content -Raw -LiteralPath "$base\bin\pnpm.cmd"
    if ($shim -notmatch 'global\\(v\d+\\[a-zA-Z0-9_-]+)\\node_modules\\pnpm\\pnpm\.exe') {
        throw 'Unexpected pnpm launcher layout'
    }
    $modules = Join-Path $base "global\$($Matches[1])\node_modules"
    $link = Get-Item -Force -LiteralPath "$modules\pnpm"
    $pkg = [IO.Path]::GetFullPath($link.Target, $modules)
    if (!$pkg.StartsWith("$modules\.pnpm\", [StringComparison]::OrdinalIgnoreCase) -or
        !(Test-Path -LiteralPath "$pkg\pnpm.exe" -PathType Leaf)) { throw 'Invalid pnpm target' }
    $prefix += $pkg
} catch { Write-Warning "SSH pnpm lookup failed: $_" }
if ($prefix.Count) {
    $env:Path = ($prefix + @($env:Path -split ';' | Where-Object { $_ -notin $prefix })) -join ';'
}
