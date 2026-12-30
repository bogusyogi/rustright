# Run from a fresh Dell OpenSSH PowerShell session. No persistent writes.
$ErrorActionPreference = 'Stop'
if (!$env:SSH_CONNECTION) { throw 'Use a fresh OpenSSH session' }
$before = $env:Path
$connection = $env:SSH_CONNECTION
try {
    $env:SSH_CONNECTION = ''
    & "$PSScriptRoot/RustRight-SshTools.ps1"
    if ($env:Path -cne $before) { throw 'Helper changed a non-SSH session' }
    $env:SSH_CONNECTION = $connection

    # Remove profile-added entries so a working profile cannot mask a broken helper.
    $physical = foreach ($tool in 'node.exe','pnpm.exe') {
        Split-Path (Get-Command $tool -CommandType Application).Source
    }
    $env:Path = ($before -split ';' | Where-Object { $_ -notin $physical }) -join ';'
    & "$PSScriptRoot/RustRight-SshTools.ps1"
    $once = $env:Path
    & "$PSScriptRoot/RustRight-SshTools.ps1"
    if ($once -cne $env:Path) { throw 'Repeated setup changed PATH' }
    foreach ($tool in 'node','pnpm','cargo') {
        $exe = (Get-Command "$tool.exe" -CommandType Application).Source
        if ($tool -ne 'cargo' -and (Split-Path $exe) -notin $physical) {
            throw "SSH profile and helper disagree for $tool"
        }
        $found = @(& where.exe $tool)
        if ($LASTEXITCODE -or !$found -or (Split-Path $found[0]) -ine (Split-Path $exe)) { throw "cmd resolution differs for $tool" }
        if ($tool -eq 'cargo') { continue }
        $version = & $exe --version
        if ($LASTEXITCODE -or !$version) { throw "$tool failed in PowerShell" }
        $child = & cmd.exe /d /c "$tool --version"
        if ($LASTEXITCODE -or $child -cne $version) { throw "$tool failed in cmd" }
        Write-Output "$tool $version"
    }
} finally {
    $env:Path = $before
    $env:SSH_CONNECTION = $connection
}
