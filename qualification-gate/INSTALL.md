# Install, cutover and rollback: the Dell (Windows) and the Mac (RR-9)

Written 7 December 2026 at `717764d`; updated 8 December with the owner's
decisions of that day and the Dell agent's install notes (`b8d04ea`, merged).
These are instructions for the owner and the agent that installs the gate on
the Dell and the Mac. The commands are the gate's own, each covered by the tests
named in `CONTRACT-AUDIT.md`.

The owner took the gate live on 8 December and had the old broker deleted, with
no archive and no rollback to it; a failure of the gate is fixed forward
(`DECISIONS.md`, "Also recorded by the owner on 8 December": G1 and G9). Phase 1
is kept for a trial on another machine. Phase 2 is the install. Phase 3 is what
is left of a rollback.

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

## Phase 2: install and cutover

In this order. The owner does the steps that need an administrator (1, 3 and the
key in 4); the install agent does the rest.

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
4. **The owner's public key.** Put it outside the gate's home, readable but not
   writable by the gate's account, and start the services with
   `GATE_OWNER_KEY=<path>`. From then on an owner step list is used only with
   its `.sig`. On the Dell and the Mac the owner's private key stays on the
   machine, in a folder only administrators can open, so signing a step list
   takes a UAC click or the owner's sudo password (`DECISIONS.md`, G8). Only the
   public half is given to the services.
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
10. **The old broker.** Stop it, remove it from logon and delete it, with no
    archive (`DECISIONS.md`, G9). Its code is in this repository's history at
    `ca84ba6`. Delete only the old broker's own parts: on the Dell,
    `D:\.rightkit-managed` stays, because it also holds RightKit's agent-policy
    hooks and LLVM tools.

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
  owner's step list, every program the gate starts for it, by absolute path and
  SHA-256: the sealed program, or the interpreter (for example `node`) and then
  the sealed script (`RECEIPTS.md`, "Authority inside a job"). The gate checks
  every digest before it starts the step. Installing that copy, and choosing its path, belongs to
  the RightKit migration. The path and the digest go into the owner step list
  of Phase 1 step 6 and Phase 2.
- **Dell profile paths.** RightKit's `docs/ASSEMBLED-APP.md` (G7) notes that in
  an agent shell on the Dell, `LOCALAPPDATA` and `USERPROFILE` point into a Claude
  profile. The default gate home is under the user's home folder, so for the
  gate's own account set `GATE_HOME` explicitly. Then an agent shell and a service
  never see two different homes.
- **Real-host measurement (item 5)** and RR-7 (c) are measured after the trial,
  on these machines.
