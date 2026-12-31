# Dell SSH tool resolution

Gate inherits PATH from the launching shell. On the Dell, OpenSSH PowerShell could not traverse the NVM junction or the pnpm package link. The launcher existed, so executable discovery passed. Native lock refresh then exited 1 with a Windows untrusted mount error. A PATH change in one terminal ended with that session.

The per-user PowerShell 7 profile at `D:\Documents\PowerShell\Microsoft.PowerShell_profile.ps1` loads [RustRight-SshTools.ps1](RustRight-SshTools.ps1) only for SSH. The helper reads NVM's selected directory & the current pnpm.cmd package link, checks both destinations under the installed tool roots & prepends physical executable directories to session PATH. Desktop PATH, junctions, system policy & installed package versions stay unchanged. Existing SSH sessions need reconnecting. A shell started directly with `-NoProfile` must invoke the helper itself if it did not inherit the corrected PATH.

## Install or refresh

Run on Dell with PowerShell 7 from this checkout. Back up any existing profile before editing. The actual installation on 30 December saved `$PROFILE.before-rr-20261230`.

```powershell
$dir = Split-Path $PROFILE
New-Item -ItemType Directory -Force -Path $dir | Out-Null
Copy-Item tools/windows/RustRight-SshTools.ps1 $dir -Force
if (!(Test-Path $PROFILE) -or !(Select-String -Quiet -LiteralPath $PROFILE -SimpleMatch 'RustRight-SshTools.ps1')) {
    Add-Content -LiteralPath $PROFILE -Value ''
    Add-Content -LiteralPath $PROFILE -Value 'if ($env:SSH_CONNECTION) { & "$PSScriptRoot\RustRight-SshTools.ps1" }'
}
```

## Verify from Mac

```sh
ssh win 'node --version; pnpm --version; Get-Command node,pnpm | Select-Object Source'
ssh win 'cmd.exe /d /c "node --version && pnpm --version"'
```

At qualification the expected versions were Node v26.15.0 & pnpm 12.29.0. Confirm the real Gate test `TestResolveNPMPinsWithNativePnpm` passed in the verbose test log. A skip leaves this unverified. If an upgrade changes the launcher layout, inspect the profile warning & update the resolver. Avoid changing system link policy. To undo, remove only the helper invocation from the profile & reconnect.

Run `./tools/windows/Test-RustRightSshTools.ps1` in a fresh Dell SSH PowerShell session. It removes the profile's physical tool directories from the process PATH, reloads the helper twice, verifies Node & pnpm in PowerShell and cmd, checks Cargo discovery & restores the session environment. Keep the native pnpm lock test in the Windows qualification run.
