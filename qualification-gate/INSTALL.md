# Install, cutover and rollback: the Dell (Windows) and the Mac (RR-9)

Written 7 December 2026 at `717764d`; updated 8 December with the owner's
decisions of that day and the Dell agent's install notes (`b8d04ea`, merged),
and 9 December with G10 (step lists in each repository), the Mac's privacy
grant (rustright#2) and the return install.
> **10 December 2026: signing and owner lists taken out.** The gate after `e3a2aed` signs
> nothing (`DECISIONS.md`, "Three commands, no signing"), and qualification runs
> in the cloud, not on these machines. Where this page says otherwise, the
> following no longer applies, and is kept only as the record of the 8 December
> install:
>
> - the key folder and `-ldflags "-X main.keyDir=..."` (Phase 2 step 1; the
>   variable is gone, and Go ignores the flag);
> - enrolment and pins: Phase 2 step 3, `brokerDigest`, `gate enrol`,
>   `gate verify-receipt`, `--nonce` (Phase 2 step 9, C5, Phase 3 step 4);
> - the owner public key, `GATE_OWNER_KEY`, `.sig` files, `owner-key-seen` and
>   `attestation/signed-*.json` (Phase 2 step 4, return install A3, A4, C2, C3);
> - owner step lists, `<GATE_HOME>/owner/` and `GATE_OWNER_ONLY` (Phase 1
>   steps 5 and 6, Phase 2 step 4, return install A3 to C3): the gate now reads
>   only the commit's `gate.json`, held to `<GATE_HOME>/floor.json` if a
>   machine pins one (`ARCHITECTURE.md`, "Step lists").
>
> Application release signing by a package step (`RECEIPTS.md`, "Authority
> inside a job") is unchanged.

> **11 December 2026: do not follow the body of this page as written.** It
> is the record of the 8 and 9 December installs, and several of its steps
> name things the gate no longer has: `gate enrol`, `GATE_OWNER_ONLY`,
> `GATE_OWNER_KEY`, the key folder and `-ldflags "-X main.keyDir=..."`. An
> installer who runs them fails at `gate enrol`. What an install is today:
> build the gate (`go build -trimpath -o <folder>/gate .` in
> `qualification-gate/src`) and the standard's check (below) into a folder
> only an administrator can write; set `GATE_HOME`; pin the floor (below);
> `gate standin install`; `gh` signed in for the account the gate runs as;
> start `gate serve` and `gate broker`; `gate doctor` must be clean. None of
> the launchers' signing or owner-list settings are set. The page is
> rewritten when the merged gate goes onto the Dell and the Mac
> (`CROSS-REPO.md`, H1), from what that install shows.
>
> **12 December 2026: no administrator** (the owner's decision, `DECISIONS.md`).
> The gate and `gate-standard` install in a folder the build account itself
> writes, with no UAC prompt and no `sudo`, so an install needs no one at the
> machine: on the Mac `~/Library/RustRight/bin` and the gate's home
> `~/Library/RustRight/home` on the internal disk (a home under `/Volumes/...` is
> blocked by macOS privacy control for launchd agents); on the Dell
> `%LOCALAPPDATA%\RustRight\bin`, or the folder already installed. The services
> are the account's own: launchd agents in `~/Library/LaunchAgents` on the Mac, the
> account's scheduled tasks on the Dell. Every step on this page that says "as
> administrator", the key folder, enrolment and `sudo` is retired. Against a
> swapped gate: the agents' hooks ask the owner before writing the gate's folder,
> and `gate doctor` prints the installed gate's commit and SHA-256, to compare
> with the qualified commit (`CROSS-REPO.md`). Accepted limit: a program of the
> build account can replace the gate and what records it.
>
> **12 December 2026: every installed program is signed (the owner's hard rule).**
> Nothing installed on the owner's machines may be unsigned or change its
> identity with each install. An unsigned program (the Go linker signs it ad
> hoc) is a new program to the operating system on every build, so every grant
> tied to it, such as the Mac's Full Disk Access, silently stops applying. An
> install is not done until:
>
> 1. `gate` and `gate-standard` are signed before they are put in place. Mac:
>    `codesign -f -s "Developer ID Application: Adrian D'souza (6KLGD3LLKF)" --identifier dev.rustright.gate <folder>/gate`
>    and `--identifier dev.rustright.gate-standard` for `gate-standard`; the
>    identifier and team stay the same across builds, so a grant made once
>    holds. Dell: the provisioned RightKit Windows signer
>    (`right-release sign-windows`, `docs/rules/release-signing.md`).
>    Sign a copy, then stop the services, swap and start them.
> 2. `gate standin install` runs after signing, so every stand-in
>    (`gate-rustc`, `bin/native/*`) is a copy of the signed program.
> 3. Each of them verifies: `codesign -v` and `codesign -dv` showing
>    `TeamIdentifier=6KLGD3LLKF` on the Mac, `Get-AuthenticodeSignature`
>    Status `Valid` on the Dell. One ad hoc or unsigned file fails the install.
>
> **11 December 2026: the standard check, and no Python.** The app standard's
> check (`STANDARD.md`) is a Go program in this repository. To make it this
> machine's floor, so that every step list that names
> `{"id": "standard", "standard": true}` is held to it:
>
> 1. In `qualification-gate/src`: `go build -trimpath -o <folder>/gate-standard ./standard`
>    (`gate-standard.exe` on the Dell), into the folder the gate itself is
>    installed in.
> 2. Write `<GATE_HOME>/floor.json`:
>    `{"cmd": ["<folder>/gate-standard"], "sha256": ["<its SHA-256>"]}`.
>    `shasum -a 256` on the Mac and `Get-FileHash` on the Dell give the digest.
> 3. `gate doctor` then prints the standard check it holds lists to.
>
> The gate refuses to run a pinned program whose SHA-256 is not the one in
> `floor.json`, so a new version of the check is a new build and a new pin.
> Until the consolidation says which program is the floor (`CROSS-REPO.md`,
> R5), pin it on a machine only where the owner has said so: a step list
> that names the standard check is refused on a machine that pins none, and
> one that does not name it is refused on a machine that pins one.
> Nothing the gate needs on a machine that builds apps is Python any more.

These are instructions for the owner and the agent that installs the gate on
the Dell and the Mac. The commands are the gate's own, each covered by the tests
named in `CONTRACT-AUDIT.md`.

The owner took the gate live on 8 December and had the old broker deleted, with
no archive and no rollback to it; a failure of the gate is fixed forward
(`DECISIONS.md`, "Also recorded by the owner on 8 December": G1 and G9). Phase 1
is kept for a trial on another machine. Phase 2 is the install, and the return
install replaces the program installed then. Phase 3 is what is left of a rollback.

## Phase 1: an isolated trial beside the old installation

The trial uses its own gate home and never runs `gate standin block`. Blocking
edits Cargo's own configuration, which the old broker also reads (`gate standin
block` warns that it refuses the old gate's compiles as well).

1. Build the gate on the machine from the qualified commit:
   `cd qualification-gate/src && go build -trimpath -o <trial>/gate[.exe] .`
   Record its SHA-256: it is the `brokerDigest` a receipt is pinned to.
2. In one terminal, set `GATE_HOME=<trial>/home` for every command below. Do not
   change `CARGO_HOME`, `PATH` or anything the old broker reads.
3. `gate doctor` shows the home, the cores and budget, the memory rule, process
   ownership (Job Objects on Windows, process groups on macOS) and the stand-in.
   Process ownership must not say unavailable; the gate refuses every job if it does.
4. `gate standin install`. This installs the Rust stand-in and the native stand-ins
   in `<trial>/home/bin`. It does not block anything.
5. Start `gate serve` and `gate broker`, each in its own terminal, with the same
   `GATE_HOME` and `GATE_OWNER_ONLY=0`.
6. The step list is the repository's own `gate.json`, committed (`DECISIONS.md`,
   G10). Nothing is signed and nothing goes in `<trial>/home/owner`.
7. `gate run <repository> --to build` then `gate wait <job>`. `--to build` also
   runs the workspace's `tests` steps: tests are not a stage, and they run in
   the test lane after the last compile stage at every `--to` but `check`. Read
   `<trial>/home/jobs/<job>/result.json`. Running it again on the same commit must
   run nothing. A leaf edit must rebuild only the crates it affects (the log names them).
8. To end the trial, stop both services and delete `<trial>`. Nothing else changed.

## Phase 2: install and cutover

In this order. The owner does the steps that need an administrator (1, 3, and
on the Mac the grant in 8); the install agent does the rest.

1. **The program.** Build with the key folder set (`PROTECTION.md`, section 4):
   `go build -trimpath -ldflags "-X main.keyDir=<folder>" -o <gate> .` Use
   `C:\ProgramData\RustRight\Gate` on the Dell and
   `/Library/Application Support/RustRight Gate` on the Mac. Install `<gate>`
   where only an administrator can write. On the Dell that is
   `C:\Program Files\RustRight\gate.exe`; on the Mac, `/usr/local/libexec/rustright/gate`.
2. **The account.** The gate's services run under the machine's build account,
   the one agents and developers use. It can read the key folder but not write
   it. That is all the key folder needs; a separate service account is not
   required. The build account should not be an administrator. On the Dell and
   the Mac the owner's own accounts stay the build accounts although they are
   administrators, provided UAC prompts on the Dell and sudo asks for a password
   on the Mac, with no NOPASSWD rule (`DECISIONS.md`, G8). Check both and report
   the result. The gate then cannot write the key folder without that prompt.
   Known limit: the account the gate runs as can read the gate's key. The key
   folder stops the key being replaced; it does not stop that account signing
   with the key it can read.
3. **Enrolment.** As administrator, create the key folder and run `gate enrol`.
   Then give the gate's account read access only (Mac: owner root, the gate
   account's group, folder 0750, `key.json` 0640; Dell: an ACL with read for
   that account and inheritance off). Record the printed pins (`keyId`,
   `publicKey`, `host`, `brokerDigest`) in the consumers' configuration. Never
   read them back from the machine later.
4. **Step lists.** Each repository carries its step list as `gate.json` in the
   commit, unsigned (`DECISIONS.md`, G10). Start both services with
   `GATE_OWNER_ONLY=0`. The one exception is the gate's own repository: its
   list stays in `<GATE_HOME>/owner/<repository>.json` with its `.sig`, and
   the services are given the owner's public key with `GATE_OWNER_KEY=<path>`.
   Put the key outside the gate's home, readable but not writable by the gate's
   account. The private key stays where G8 put it, so signing the gate's list
   takes a UAC click or the owner's sudo password.
   - A repository with a list in `<GATE_HOME>/owner` uses that list, which must
     be signed. Once a list has been taken under the key, its repository
     never falls back to `gate.json`, even if the list is removed. Move every
     other owner list and its `.sig` out of that folder, keeping them as
     evidence. For a repository whose signed list was ever used, also remove
     `<GATE_HOME>/attestation/signed-<repository>.json`, because the gate
     remembers it there.
   - While a key named by `GATE_OWNER_KEY` is missing, no `gate.json` is
     taken at all.
   - Any other repository uses the `gate.json` of the commit asked for.

   `gate doctor` then says "gate.json in a commit is accepted where there is no
   owner list". A job's `result.json` names its source as `commit: gate.json`,
   or `owner: <path>` for the gate's own repository. Gates built before
   `d84ab75` refuse every `gate.json` while an owner key is installed; on
   those, leave `GATE_OWNER_KEY` unset (orthic #25). Whether a step that signs a
   release stays under the owner's key is not ruled (G10, orthic #29).
5. **The home.** Leave `GATE_HOME` at its default (`.simple-gate` in the gate
   account's home folder), or set it for that account. Do not reuse the trial's home.
6. **Stand-ins.** As the build account: `gate standin install`, then
   `gate standin block`. Blocking edits the Cargo configuration of the account
   that runs it, so run it as every account that builds on the machine. If Cargo's configuration already has a `[build]`
   section, the gate does not edit it and prints the line to add. From then on
   every Cargo build on the account goes through the gate, including the old
   broker's.
7. **Native tools outside the gate.** Put `<GATE_HOME>/bin/native` first on the
   build account's `PATH`, for shells and IDEs. Steps the gate starts already get
   it first. A tool started by its full path is not seen (`ARCHITECTURE.md`).
8. **Services.** Start `gate serve` and `gate broker` at logon of the gate's
   account: on the Dell, two Task Scheduler tasks ("At log on", "Run whether user
   is logged on or not" off, restart on failure); on the Mac, two launchd agents
   in `~/Library/LaunchAgents` with `KeepAlive`. Each carries the same
   `GATE_HOME` and `GATE_OWNER_ONLY=0`.

   On the Mac, when the gate's home or the repositories are on an external
   volume (`/Volumes/...`), macOS privacy control blocks a launchd agent's
   `open()` there until the program has a grant, and it waits silently.
   `gate doctor` shows both services DOWN, though launchd shows them running,
   so `KeepAlive` never restarts them (rustright#2). Before loading the agents,
   as administrator, add the installed program in System Settings → Privacy &
   Security → Full Disk Access (the + button). Removable Volumes under Files and
   Folders also works, if macOS has listed the program there. An unsigned
   program (the Go linker signs it ad hoc) is known to macOS by its code hash,
   so every replacement of the program needs the grant again: remove the old
   entry and add the new program. Signing it with a stable identity, a
   code-signing certificate in the administrator's keychain
   (`codesign -f -s "<certificate>" <gate>`), keeps the grant across
   replacements. Sign it before step 3, because signing changes the
   program's SHA-256, which is its `brokerDigest`.
9. **Check.** `gate doctor` must show both services up, the stand-in installed,
   compiles outside the gate refused, and process ownership available, and no
   `PROBLEM:` line. One it names is a `cargo` on the PATH that is not Cargo's
   own (the old system left `cargo.cmd` first on the Dell's PATH, and a gate
   step's builds went to its deleted broker: rustright#1). Remove that file, or
   its folder from the PATH, and run `gate doctor` again; a request that runs
   cargo is refused until then. Then `gate doctor <repo>` for each app: every
   program its steps name must be found. Then run
   Phase 1 steps 7 again, against the real home, with `--nonce`, and verify the
   receipt with `gate verify-receipt` and the recorded pins.
10. **The old broker.** Stop it, remove it from logon and delete it, with no
    archive (`DECISIONS.md`, G9). Its code is in this repository's history at
    `ca84ba6`. Delete only the old broker's own parts: on the Dell,
    `D:\.rightkit-managed` stays, because it also holds RightKit's agent-policy
    hooks and LLVM tools.

## The return install: 0.5.0 to the candidate

On their return, the Dell and the Mac replace the gate installed on 8 December
(0.5.0, at `bed80f9` or earlier) with the requalified candidate `8a3d572`. The
key folder, the key and the gate's home stay as they are. First comes the
closing report on orthic #9, before anything is installed. The owner runs one
elevated command on each machine (B). The install agent does the rest (A and C),
as the build account, without elevation. The candidate still calls itself 0.5.0,
so the program is known by its SHA-256.

**A. Before (install agent, each machine).**

1. Build the candidate with the installed program's flags. `go version -m <installed
   gate>` shows its `-ldflags` (the `main.keyDir` of Phase 2 step 1). Then, from
   `8a3d572`, run `cd qualification-gate/src && go build -trimpath -ldflags "<the
   same>" -o <stage>/gate[.exe] .`. `<stage>` is a folder of the build account,
   outside the gate's home. Record the program's SHA-256, `<sha>`.
2. Stop both services. On the Dell, stop the two scheduled tasks
   (`Get-ScheduledTask | ? { "$($_.Actions.Execute) $($_.Actions.Arguments)" -match 'gate' }`),
   then check that no `gate.exe` is left running. On the Mac, run
   `launchctl bootout gui/$(id -u) <plist>` for each agent
   (`grep -l rustright/gate ~/Library/LaunchAgents/*.plist`). Also end any
   gate started from an SSH session: `pkill -f 'rustright/gate (serve|broker)'`.
3. Give both services `GATE_OWNER_KEY` again, with `GATE_OWNER_ONLY=0` as
   before. On the 0.5.0 it had to be left unset (orthic #25). The candidate
   needs it to take the gate's own signed list. On the Dell, take out of each
   launcher the line that drops `GATE_OWNER_KEY`, so the services get the
   user-level value. On the Mac, run
   `plutil -replace EnvironmentVariables.GATE_OWNER_KEY -string <public key> <plist>`
   on each plist. Check that each also sets `GATE_HOME` and
   `GATE_OWNER_ONLY` (`-string 0`). The public key's path is the one
   `mac-admin.sh` used.
4. In `<GATE_HOME>/owner` keep only `rustright.json` and its `.sig`. Move
   every other list and its `.sig` out, keeping them as evidence. Delete
   `<GATE_HOME>/attestation/signed-<repository>.json` for every repository
   but rustright. The 0.5.0 writes no such marker, so normally there is none.
   The candidate writes one the first time it takes a signed list, and from
   then on that repository never uses its `gate.json`. This is why the moves
   come before the first start. Keep `owner-key-seen`.

**B. The one elevated command (the owner).** The agent fills in `<stage>` and
`<sha>`, and `<installed>` if the launchers or plists start another path. It
posts the command in a needs:adrian issue. Each command copies the program into
the protected folder, checks the SHA-256 of that copy, and only then puts it in
place. A different program is removed and nothing changes.

Dell, in PowerShell run as administrator:

```powershell
& { $new = '<stage>\gate.exe'; $sha = '<sha>'; $dst = 'C:\Program Files\RustRight\gate.exe'
    Copy-Item $new "$dst.new" -Force
    if ((Get-FileHash "$dst.new" -Algorithm SHA256).Hash -ne $sha) { Remove-Item "$dst.new"; throw 'not the program that was built' }
    Move-Item "$dst.new" $dst -Force; (Get-FileHash $dst -Algorithm SHA256).Hash }
```

Mac, in Terminal:

```sh
sudo sh -c 'set -e; new=<stage>/gate; sha=<sha>; dst=/usr/local/libexec/rustright/gate
  install -o root -g wheel -m 0755 "$new" "$dst.new"
  [ "$(shasum -a 256 "$dst.new" | cut -d" " -f1)" = "$sha" ] || { rm -f "$dst.new"; echo "not the program that was built"; exit 1; }
  mv -f "$dst.new" "$dst"; shasum -a 256 "$dst"'
```

On the Mac, the program is unsigned, so the new one needs the privacy grant
again before the agents are loaded (Phase 2 step 8, orthic #24): in Full Disk
Access, remove the old `gate` and add `/usr/local/libexec/rustright/gate`. No
command does this.

**C. After (install agent).**

1. Start both services: on the Dell, `Start-ScheduledTask` for each task; on the
   Mac, `launchctl bootstrap gui/$(id -u) <plist>` for each agent.
2. `gate doctor` prints the mode of the shell that runs it, not the services'.
   So run it with the services' `GATE_HOME`, `GATE_OWNER_ONLY=0` and
   `GATE_OWNER_KEY`. It must show:
   - both services up;
   - "gate.json in a commit is accepted where there is no owner list";
   - process ownership available;
   - compiles outside the gate refused;
   - `this program:` the installed path, whose SHA-256 is `<sha>`.
3. One build of an app at a commit with `gate.json`. Its `result.json` names
   `commit: gate.json`. Run it again on the same commit: nothing runs
   (rustright#5). One build of rustright, whose source reads
   `owner: <GATE_HOME>/owner/rustright.json`. If that list does not fit
   rustright's tree, re-signing it is the owner's (orthic #20).
4. A second commit for a busy workspace queues and runs after the first (G12,
   orthic #9 check 8).
5. `<sha>` is the new `brokerDigest`. The key, its `keyId`, the public key and
   the host do not change. A consumer pinned to the old digest refuses the new
   receipts until `<sha>` is added to its pins. Receipts made before keep
   verifying against the old digest.
6. Report on orthic #9 for each machine: `<sha>`, the doctor lines, and the job
   ids.

## Phase 3: if the gate must be stopped

There is no rollback to the old broker: it is deleted, and a failure of the gate
is fixed forward (`DECISIONS.md`, G9). To take the gate out of the way while a
fix is made:

1. Stop the gate's two services and remove their logon entries.
2. Remove `<GATE_HOME>/bin/native` from the `PATH`.
3. `gate standin unblock`. This takes the gate's line back out of Cargo's
   configuration. If the line was added by hand in step 6, remove it by hand.
   Cargo then builds without any gate until the fixed gate is installed.
4. Keep the key folder and the gate's home as evidence. Receipts already made
   still verify against the recorded pins.

## Open, and not this repository's

- **The sealed RightKit copy.** R2.2 asks what installs it now that the old
  installer is gone. On the gate's side, a package step that signs pins, in the
  step list, every program the gate starts for it, by absolute path and
  SHA-256: the sealed program, or the interpreter (for example `node`) and then
  the sealed script (`RECEIPTS.md`, "Authority inside a job"). The gate checks
  every digest before it starts the step. Installing that copy, and choosing its path, belongs to
  the RightKit migration. The path and the digest go into RightKit's step list
  (its `gate.json`, Phase 2 step 4). Under G10 that list is in the commit, so
  the pin is whatever the commit says: whether a signing step stays under the
  owner's key is not ruled.
- **Dell profile paths.** RightKit's `docs/ASSEMBLED-APP.md` (G7) notes that in
  an agent shell on the Dell, `LOCALAPPDATA` and `USERPROFILE` point into a Claude
  profile. The default gate home is under the user's home folder, so for the
  gate's own account set `GATE_HOME` explicitly. Then an agent shell and a service
  never see two different homes.
- **Real-host measurement (item 5)** and RR-7 (c) are measured after the trial,
  on these machines.
