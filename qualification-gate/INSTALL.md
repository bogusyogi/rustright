# Install, cutover and rollback: the Dell (Windows) and the Mac (RR-9)

Written 7 December 2026 at `717764d`. These are instructions for the owner. Nothing
here has been run on either machine. Both still run the previous RustRight broker,
and until checkpoint 6 they stay untouched. The commands are the gate's own, each
covered by the tests named in `CONTRACT-AUDIT.md`. The service registration (Task
Scheduler, launchd) has not been tried on either machine.

There are three phases. Phase 1 can be done whenever the owner authorises a trial,
and changes nothing the old installation uses. Phases 2 and 3 are checkpoint 6.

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
   `GATE_HOME`.
6. Put the repository's owner step list in `<trial>/home/owner/<repository>.json`.
   The commit's own `gate.json` is not used unless the owner allows it.
7. `gate run <repository> --to build` then `gate wait <job>`. Read
   `<trial>/home/jobs/<job>/result.json`. Running it again on the same commit must
   run nothing. A leaf edit must rebuild only the crates it affects (the log names them).
8. To end the trial, stop both services and delete `<trial>`. Nothing else changed.

## Phase 2: cutover (checkpoint 6, owner only)

In this order. Each step can be undone by the matching step of Phase 3.

1. **The program.** Build with the key folder set (`PROTECTION.md`, section 4):
   `go build -trimpath -ldflags "-X main.keyDir=<folder>" -o <gate> .` Use
   `C:\ProgramData\RustRight\Gate` on the Dell and
   `/Library/Application Support/RustRight Gate` on the Mac. Install `<gate>`
   where only an administrator can write. On the Dell that is
   `C:\Program Files\RustRight\gate.exe`; on the Mac, `/usr/local/libexec/rustright/gate`.
2. **The account.** The gate's services run under the machine's build account,
   the one agents and developers use, and that account is not an administrator.
   It can read the key folder but not write it. That is all the key folder needs;
   a separate service account is not required.
3. **Enrolment.** As administrator, create the key folder and run `gate enrol`.
   Then give the gate's account read access only (Mac: owner root, the gate
   account's group, folder 0750, `key.json` 0640; Dell: an ACL with read for
   that account and inheritance off). Record the printed pins (`keyId`,
   `publicKey`, `host`, `brokerDigest`) in the consumers' configuration. Never
   read them back from the machine later.
4. **The owner's public key.** Put it outside the gate's home, readable but not
   writable by the gate's account, and start the services with
   `GATE_OWNER_KEY=<path>`. From then on an owner step list is used only with
   its `.sig`.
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
   `GATE_HOME` and `GATE_OWNER_KEY`. Not yet tried on either machine.
9. **Check.** `gate doctor` must show both services up, the stand-in installed,
   compiles outside the gate refused, and process ownership available. Then run
   Phase 1 steps 7 again, against the real home, with `--nonce`, and verify the
   receipt with `gate verify-receipt` and the recorded pins.
10. **The old broker.** Stop it and remove it from logon. Do not delete it until
    the owner closes the rollback window.

## The owner's decisions of 8 December 2026

Recorded as the owner gave them, for the Dell and the Mac:

> 1. The owner private key stays on each machine, in a folder only administrators can open. Signing takes a UAC click or my sudo password.
> 2. My accounts adrds and adrdsouza stay as the build accounts even though they're administrators, as long as UAC prompts on the Dell and sudo asks for a password on the Mac (no NOPASSWD). Check both and report the result.

Decision 2 replaces, on these two machines, the requirement of Phase 2 step 2
that the build account is not an administrator. Decision 1 is how Phase 2 step 4
is met on them: the owner's private key is in an administrator-only folder on the
machine, and only its public half is given to the services with `GATE_OWNER_KEY`.

The owner's decision on the old broker, the same day:

> My decision, 8 December 2026: the old broker is deleted now, with no archive and no rollback to it. Its code is in RustRight's git history, and if the new gate breaks, we fix forward.

This replaces Phase 2 step 10's "Do not delete it until the owner closes the
rollback window" on the Dell and the Mac, and Phase 3 step 4 (restart the old
broker) no longer applies to them: a failure of the gate is fixed forward.

## Phase 3: rollback

Undo in the reverse order. Nothing of the old installation was removed in Phase 2.

1. Stop the gate's two services and remove their logon entries.
2. Remove `<GATE_HOME>/bin/native` from the `PATH`.
3. `gate standin unblock`. This takes the gate's line back out of Cargo's
   configuration. If the line was added by hand in step 6, remove it by hand.
4. Restart the old broker and its logon entry.
5. Keep the key folder and the gate's home as evidence. Receipts already made
   still verify against the recorded pins.

## Open, and not this repository's

- **The sealed RightKit copy.** R2.2 asks what installs it now that the old
  installer is gone. On the gate's side, a package step that signs names the
  sealed program by absolute path and SHA-256 in the owner's step list
  (`"signs": {"program", "sha256"}`). The gate checks that digest before it
  starts the program. Installing that copy, and choosing its path, belongs to
  the RightKit migration. The path and the digest go into the owner step list
  of Phase 1 step 6 and Phase 2.
- **Dell profile paths.** RightKit's `docs/ASSEMBLED-APP.md` (G7) notes that in
  an agent shell on the Dell, `LOCALAPPDATA` and `USERPROFILE` point into a Claude
  profile. The default gate home is under the user's home folder, so for the
  gate's own account set `GATE_HOME` explicitly. Then an agent shell and a service
  never see two different homes.
- **Real-host measurement (item 5)** and RR-7 (c) are measured after the trial,
  on these machines.
