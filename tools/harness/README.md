# Harness-level C: block (rustright#93)

Agents (Claude, Codex and everything they spawn) run at **Low integrity**. The kernel then refuses their writes
to anything at Medium integrity, which is all of `C:\Users\<user>`, `C:\ProgramData` and `C:\Windows`, without
changing those folders. The D: work roots are labelled Low, so work continues there.

## Pieces

| Piece | What it does |
| --- | --- |
| `crates/rustright-agent-launch` | `rustright-agent-launch [--env-map <json or @file>] -- <program> [args]`. Builds a restricted token from the caller's (privileges stripped), lowers it to Low (S-1-16-4096), applies the env map (TEMP/TMP and cache variables), proves the block, then runs the program with `CreateProcessAsUserW`. Children inherit the token. |
| Broker pipe label | The broker pipe gets `S:(ML;;NW;;;LW)` merged with the process default DACL (`crates/rustright-broker/src/server/pipe_security.rs`), so Low clients can connect. The DACL still decides who may. The Pulse pipe needs the same change in Pulse. |
| `apply-harness-block.ps1` | Elevated, `-Apply` / `-Undo` / `-WhatIf` (default). Labels the roots, merges the hook into the Claude and Codex settings, and rewrites the desktop shortcuts and Start-menu entries. Everything it replaces is backed up under `D:\agent-env\harness-backup`, listed in `D:\agent-env\harness-before.json`. |
| `deny-c-writes.mjs` | PreToolUse hook. Refuses Write/Edit/MultiEdit/NotebookEdit/apply_patch to a C: path, and Bash/PowerShell commands whose redirects or write-verb targets resolve to C:. Exit 2 blocks, 0 allows. Defence in depth: the token is the real control. |

### Hook rules in brief

- Redirect targets (`>`, `>>`) must not resolve to C:. Relative targets resolve against the call's cwd. A target with an
  unresolvable variable is refused. `2>&1`, `$null`, `NUL` and `/dev/null` are fine.
- Write verbs (Out-File, Set-Content, Add-Content, New-Item, Copy-Item, Move-Item, tee, touch, mkdir, rm, mv, cp, curl,
  ...) refuse a C: argument. For copy-like verbs only the destination counts, so copying out of C: is allowed.
- Nested `powershell -Command`, `cmd /c`, `bash -c` payloads are inspected.
- `%LOCALAPPDATA%\Low` is allowed (see below).

### Self-probe

Before handing over, the launcher starts itself as a Low child (`--internal-probe <file>`) that tries to create a file
in `%USERPROFILE%`, the caller's original `%TEMP%` and `%ProgramData%` (system-drive targets only). The launch is refused
unless every probe is **denied**; a created file (removed again), or a probe that fails for any other reason, refuses.
It also warns if a Low child cannot write the new TEMP (the D: root is not labelled Low yet).

## Named OS exceptions

These stay writable or are written by someone other than the agent. The block does not claim to cover them.

- The profile hive (`NTUSER.DAT`) and the Credential/Crypto stores, written by system services.
- `%LOCALAPPDATA%\Low`, the one profile folder Low integrity may write. Redirect it with a junction to D: if a tool uses it.
- The Event Log and ETW.
- Windows Update and Defender.
- The pagefile.
- Binaries of installed apps (Claude desktop, Pulse, Codex), changed by their installers.

## Applying

Elevated PowerShell, once, after the scratch test passes:

    .\apply-harness-block.ps1             # preview (WhatIf)
    .\apply-harness-block.ps1 -Apply
    .\apply-harness-block.ps1 -Undo

Notes: labelling uses `/T` so existing files become Low too (a root labelled only for new children would leave current
files unwritable). Run it as the agent's account, or pass `-UserProfilePath`. Codex hooks go to `~/.codex/hooks.json`
in the Claude-compatible shape; check that against the installed Codex version. Packaged (MSIX/Store) shortcuts are
left alone with a warning. Undo removes only our hook entry (later edits survive) and copies the `.lnk` backups back.

## Scratch test procedure

Use a scratch D: root and a scratch Claude CLI session before wrapping any live chat. No live chat is touched.

1. Label only the scratch root: `icacls D:\scratch /setintegritylevel "(OI)(CI)low" /T`.
2. Unit tests: `node --test tools/harness/` and `cargo test -p rustright-agent-launch -p rustright-broker`.
3. Manual Low-IL test (Windows): `cargo test -p rustright-agent-launch -- --ignored` runs
   `cmd /c echo x > %USERPROFILE%\rr-lowil-probe.txt` at Low and asserts access denied.
4. Wrapped Claude: `rustright-agent-launch --env-map @D:\agent-env\agent-env-map.json -- claude`, then inside it run
   `right-release disk probe`. Expect C: (profile, local-temp, os-temp) **blocked**, D: roots allowed, exit 0.
5. Wrapped Codex: the same with `-- codex`.
6. Grandchild: from the wrapped session run `cmd /c right-release disk probe`, and
   `powershell -c "node -e \"require('child_process').execSync('right-release disk probe',{stdio:'inherit'})\""`.
   Same result, which shows the token is inherited.
7. Broker and Pulse reachable from the wrapped session: `rustright --version`, a broker round trip, a Pulse send.
8. Post the probe output on #93, before and after `-Apply`.
