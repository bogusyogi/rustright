# ADR 0003: In-place compile with the gated source frozen

Date: 28 October 2026
Status: retired at contract step 8 (BROKER-CONTRACT.md §3, §12). Until step 8 lands the mode is live on the Mac, where it leaked an immutable freeze once on 2026-10-28 (BROKER-CONTRACT.md §3). The earlier status line, "proposed", was wrong.
Relates to: workspace rule "compile in the primary checkout"; `check_admission.rs` (`checked_snapshot`, `Execution.root`); ADR 0001

## Decision

Add an optional second compile mode, host config `buildRules.checkAdmission.compileInPlace` (default `false`). When `true`, a checked compile does not run in the immutable snapshot under `<data root>/checked-trees/`. At START the broker freezes the gated source of the primary checkout read-only, binds the frozen bytes to the gate's verdict, spawns cargo with the checkout itself as its directory (same target directory as today), verifies the freeze and the bytes after cargo exits, and then undoes the freeze. The snapshot mode is unchanged, stays the default, and stays the strict mode.

This mode exists because the snapshot gives every compile fresh mtimes (cargo's fingerprints then rebuild) and compiles somewhere other than where the developer works. It buys the warm target and the "primary checkout" rule. It pays for them with a weaker guarantee, stated exactly below.

## Scope

Frozen, and nothing else:

- every path the tree id covers: `git ls-files --cached --others --exclude-standard` run in the checkout (tracked files plus untracked files git does not ignore);
- the declared compile inputs (`.rightkit/compile-inputs.json`), whole subtrees, ignored contents included, because their digest is part of the verdict;
- every directory from those paths up to and including the repository root is *enumerated* (walked, identity-checked), but carries no barrier: see the directory rule below.

Never frozen: `.git`, ignored paths outside a declared input (`target/`, `node_modules/`, `dist/` unless declared), anything above the root, and (rule below) any directory.

### Directory rule: files carry the barrier, directories stay open

Measured on RightBoss (RightKit fullA-18): full class A writes nothing inside tracked directories, but other stages and app test suites create ignored entries directly inside tracked directories (`packages/*/dist` by `tsc`, `packages/doc-render/test/.e2e-out`, vitest result and cache directories). A barrier on a tracked directory refuses creating or renaming an entry in it, so it would break those runs when the ignored directory does not exist yet. Which directories will receive an ignored output is not knowable at freeze time. Options considered:

- (a) keep directories frozen and require ignored outputs to pre-exist. Proves the strongest thing (no entry can be created, removed or renamed in a tracked directory) but is wrong for any run that creates an output directory, and "pre-create everything" is not a list anyone can maintain.
- (b) freeze files only; a new entry in a tracked directory is allowed by the platform and detected afterwards. Detection is the bind that already exists: the tree id (`git add -A` into a scratch index) and the `all=` byte digest are recomputed after the compile, so any new or changed non-ignored file anywhere is a breach, and ignored entries cannot change either value.
- (c) freeze only directories that hold no ignored entry at freeze time. Does not help: the case that breaks is the ignored directory that is absent at freeze time.

Chosen: (b). It keeps "a tracked-path creation or rename during the compile is blocked or detected": modifying, truncating, unlinking or renaming a tracked file is blocked (an immutable file, or a file with `DELETE`/write denied, cannot be changed, unlinked or renamed); creating a new non-ignored file anywhere is allowed by the platform and is a breach at the end (`RK_SOURCE_FREEZE_BREACHED`, result discarded), which also covers the root. What (b) gives up compared with (a):

- A new non-ignored file created and removed again within the compile is not seen: the tree id looks only at the end state. This is the same A-B-A class as the owner clearing a flag, and is covered by the same non-guarantee.
- A tracked directory can be renamed or moved away (its children's flags do not stop that). Verification reports it (the files are not where they were: breach, result discarded) and the restore reports the files as anomalies, but the files keep their barrier at the new path, because restore walks the journaled paths. Recovery from that is manual (`chflags -R nouchg` on macOS, `icacls` reset on Windows); it needs a writer that renames directories during a cargo compile.
- An empty directory created in a tracked directory is neither blocked nor detected; it has no bytes and no tree-id effect.

The mechanism keeps the directory barrier as an internal capability (`freeze_with(..., directories: true)`, `FREEZE_DIRECTORIES = false`), exercised by the policy tests and not wired to the broker or to config. Journals written with directory entries restore as such.

Enumeration and every later step walk descriptor-relative and no-follow (`rustright_policy::no_follow_walk`: `openat(O_NOFOLLOW)` and `fstatat(AT_SYMLINK_NOFOLLOW)` on Unix, no-follow handles without `FILE_SHARE_DELETE` on Windows). A symbolic link, junction, mount point or special file in scope is refused, not followed. A directory where the tree lists a file (a submodule, a nested repository), a listed name that escapes the root or names `.git`, a non-UTF-8 name, and more than 250,000 paths are refused. Refusal tells the operator to turn the switch off for that repository.

## Mechanism

Code: `crates/rustright-policy/src/source_freeze/` (mechanism: scope, journal, session, platform backends) and `crates/rustright-broker/src/job_service/in_place.rs` (wiring: per-repository lock, bind, verify). The mechanism lives in `rustright-policy` because the no-follow walk (`Dir`, `Entry`) is `pub(crate)` there and the barrier is applied through the walk's own verified descriptors; `rustright-broker` already depends on `rustright-policy`. `rustright-policy` gains `windows-sys` as a Windows-only dependency: the crate is already in `Cargo.lock` (0.59.0, used by the broker), so only the dependency edge is new (`Cargo.lock` has the one added line, which `cargo` would write itself).

Sequence at START (`service.rs`, after the output roots are pinned, before the spawn):

1. Take the repository's in-place compile lock (an async mutex per canonical checkout; waiting is cancellable). Two in-place compiles of one repository run one after the other: a second freeze would record the first one's barrier as the files' own state and leave the checkout frozen for good.
2. Restore any leftover journal of this repository first; a journal that cannot be restored refuses with `RK_SOURCE_FREEZE_UNRESTORED`; a journal another process holds locked is a live freeze and refuses.
3. Plan: walk the scope and read every path's exact state (macOS `st_flags`, all bits; Windows the DACL as SDDL, explicit and inherited ACEs and the protection flag, plus attributes; both: size, mtime, ctime, identity).
4. Write the plan durably: temporary file, `F_FULLFSYNC` (macOS) or `fsync`, rename into place, directory sync (Windows: `MOVEFILE_WRITE_THROUGH`). The journal either does not exist or holds the whole plan. The journal file carries an exclusive advisory lock for the freeze's life (`flock`; Windows `LockFileEx` on a byte past end of file so readers still read), so recovery in another process can tell a live freeze from a dead one.
5. Apply the barrier in batches of 256. Before a batch, append and flush `freezing upto=k`; only then mutate. Files only (the directory rule above); with the internal directory option, files first, then directories deepest first, the root last. After each path the backend reads its state back (the baseline for verification). A failure undoes what was applied before returning.
6. Append `frozen`. Bind: the frozen checkout's tree id (`tree_of`) must equal the verdict's, the digest of its bytes (`snapshot_bytes_digest(top, tree, top)`) must equal the gate's `all=` digest when the gate named one (the receipt's `check.checkedBytes`), and `inputs_digest` must match the declared inputs. Any difference unfreezes and refuses with `RK_CHECK_ERROR`; nothing spawns.
7. Spawn cargo. `cwd`, manifest and every argument that named the checkout resolve to the checkout itself; the target directory is the generation's, as before.
8. After exit, once the process tree is confirmed reaped: verify (every frozen path still carries the barrier and has the size and mtime it had after the freeze; same object; bind again), then restore, then release the lock. Verification compares content-relevant state and flags, never ctime: the freeze itself changes ctime (and NTFS change time), and a write needs the access the barrier removes.
9. Restore: per path, put back the journaled state, read it again and require it to match (macOS: the user-settable bits; Windows: the SDDL string). A path that fails stays listed in the journal (`unrestored`), is reported in the receipt, and keeps the repository refused until restored.

Every error path out of START unfreezes: `Held` (the live freeze) restores in `Drop`, so a `?` return, a cancel, a spawn failure or a panic restores. Restoring in `Drop` cannot report; the journal records the outcome and the next admission surfaces a failure.

### macOS

`fchflags(fd, flags | UF_IMMUTABLE)` on the verified descriptor of each file and directory. Restore writes `(current & !USER_SETTABLE) | (journaled & USER_SETTABLE)` where `USER_SETTABLE = UF_NODUMP | UF_IMMUTABLE | UF_APPEND | UF_OPAQUE | UF_HIDDEN`; every other bit (`SF_*`, `UF_COMPRESSED`, `SF_DATALESS`) is never written, because chflags(2) says the last two must not be modified from user space and `SF_*` needs the super-user. A path that was already `uchg` is journaled as such and stays so.

### Windows

One explicit deny ACE for the current user's SID, not inheritable, added in front of the existing ACEs with `SetEntriesInAclW(oldDacl)` and written with `SetSecurityInfo(handle, DACL_SECURITY_INFORMATION | PROTECTED or UNPROTECTED)` on a handle opened with `READ_CONTROL | WRITE_DAC` through `open_checked_for_access` (no-follow, identity-checked). Denied: `FILE_WRITE_DATA` (= `FILE_ADD_FILE`), `FILE_APPEND_DATA` (= `FILE_ADD_SUBDIRECTORY`), `FILE_WRITE_EA`, `FILE_DELETE_CHILD`, `FILE_WRITE_ATTRIBUTES`, `DELETE`: mask `0x0001_0156`. The ACE is not inheritable so it never flows to children and `SetSecurityInfo`'s propagation changes nothing but re-deriving inherited ACEs.

Decision on `WRITE_DAC`: not denied. The owner holds `READ_CONTROL` and `WRITE_DAC` implicitly, evaluated before the DACL, unless an `OWNER RIGHTS` ACE (S-1-3-4) removes them; a deny of `WRITE_DAC` to the owner is therefore ineffective. An `OWNER RIGHTS` ACE would make it effective but would also stop this broker from restoring the DACL after a crash (it would need `SeRestorePrivilege`), which leaves the developer's checkout unwritable. Recoverability wins; the owner can clear the barrier on Windows as on macOS. A path with a NULL DACL is refused (a deny-only DACL would deny reads too). `FILE_ATTRIBUTE_READONLY` is not used: it is not honored on directories and anyone with `FILE_WRITE_ATTRIBUTES` clears it.

Restore: `ConvertStringSecurityDescriptorToSecurityDescriptorW(journaled SDDL)` then `SetSecurityInfo` with `PROTECTED_DACL_SECURITY_INFORMATION` if the original DACL was protected (SDDL `D:P...`), else `UNPROTECTED_DACL_SECURITY_INFORMATION`, so inherited ACEs are re-derived from the parent and protection is put back as it was. The result is read again and must equal the journaled SDDL.

## Guarantees

Under the stated conditions, and only these:

1. At spawn, the frozen checkout's tree id, byte digest and declared inputs equal what the gate judged (bound after the freeze, before the spawn).
2. During the compile, a writer that is not the owner of the paths, and the owner when the tool does not clear flags or ACEs, cannot write, truncate, rename or unlink a tracked file: the platform refuses (expected `EPERM` on macOS, access denied on Windows). Creating an entry in a tracked directory is allowed; a new non-ignored file is detected at the end (guarantee 3), an ignored one does not matter to the verdict. This is the claim the tests must prove (see Test plan); the macOS man pages do not describe these per-operation effects.
3. After the compile, if the barrier is missing or a frozen path's size, mtime or identity changed, or the tree/digest/inputs differ (any new non-ignored file included), the result is discarded (`RK_SOURCE_FREEZE_BREACHED`), fail closed.
4. A process tree that is not confirmed reaped discards the result.
5. Every path is restored to its exact journaled state or stays in the journal and refuses the repository by typed code; a restore is retried at admission, at broker start (before any job is admitted) and by the admin entry point; a journal that cannot be read, or a directory that cannot be listed, is never skipped or read as empty. Recovery takes a journal's exclusive lock first, then reads and folds it through the locked handle itself and checks that the pathname still names that object (device and inode; Windows volume serial and file index); a replaced path is an enumeration error naming it, never acted on.
6. Interruption at any step (crash, `kill -9`, power loss) leaves a durable plan (nothing is mutated before it exists) and an intent that covers every path that may have been mutated; recovery restores all of them; a torn last line is ignored because its step never started.

## Explicit non-guarantees

- **A-B-A by the same user.** The owner of a path can clear the flag or ACE (macOS `chflags nouchg`; Windows `WRITE_DAC`), edit, restore the bytes and the flag, and also restore the mtime, between the post-freeze bind and the post-exit verify. The mode therefore does **not** provide strict checked-byte equality against a same-user adversary. It provides it only against writers that cannot change flags or ACLs, and against accidental or concurrent edits by tools and agents that do not clear flags. The checked-tree snapshot remains the strict mode and the only one that survives an adversarial same-user agent.
- **Ignored and undeclared files are visible.** The snapshot contains only tracked bytes plus declared inputs, so a compile that reads an ignored, undeclared file fails there. In place it reads that file and compiles unchecked bytes (for example an ignored `src/generated.rs` pulled in by `mod generated;`). Hardening, not implemented: after the compile, parse the dep-info (`*.d`) files in the target directory and fail closed on any source path under the checkout that is neither in the scope nor a declared input.
- Directory renames and transient creations: see the directory rule above.
- Hard links share the inode and therefore the barrier; a path in scope that is hard-linked outside the checkout freezes the other name too, and a file replaced by a hard link to an outside file before listing looks like an in-root file (the walk's documented residual).
- A privileged writer (root; Windows elevated with `SeRestorePrivilege`, `SeBackupPrivilege`, `SeTakeOwnershipPrivilege`) is not stopped.
- `.git` is not frozen: index, refs and config can change, including `.git/info/exclude`, which changes which untracked files are in the tree.
- Windows: only the current user's SID is denied. A different user or service with write access (for example `SYSTEM`) is not stopped.
- Metadata other than the barrier: atime changes are not writes and are allowed; ctime changes caused by the freeze are expected and excluded from verification.
- The compile can still read and write everything outside the scope, including the target directory and anything the environment names.

## What legitimately writes into the source tree, and what happens

Under the directory rule only tracked files (and declared inputs) are protected. Each of these either fails with a permission error, which the compile or tool reports, or is detected at the end; none is silently tolerated.

- Writing a tracked file: `build.rs` or a proc macro writing under `src/` or the manifest directory (the Cargo Book tells build scripts to write only under `OUT_DIR`), formatters writing in place, code generators, `git checkout`, `git stash`, `git pull` into the working tree, editors saving over a tracked file. They fail with a permission error for the duration of the compile and succeed after it.
- `Cargo.lock` updates: use `--locked`; without it a stale lock fails the write.
- Creating a new non-ignored file (an editor swap or backup file in a tracked directory, a generator's new source, Finder `.DS_Store` in the root): allowed by the platform, a breach at the end, result discarded.
- Creating ignored entries, including directly inside tracked directories (`dist/` by `tsc`, a test output directory, vitest results and caches, `node_modules/.vite`, `.vitest-cache`): allowed and irrelevant to the verdict. Output roots (attested runs) may therefore sit inside tracked directories; they are still pinned before the freeze.
- The RightKit gate: full class A writes nothing inside tracked directories (RightBoss measurement); a gate cache in an ignored directory is fine. A gate that rewrote a tracked file would fail while another job's freeze is held; to be confirmed on a live host.
- Reads are unaffected, and an mtime change needs a write, so a freeze/restore cycle leaves cargo's fingerprints fresh. `git status` and `tree_of` see a changed ctime on every frozen file after each cycle (git's default `core.trustctime`), so the next index refresh rehashes those files; slower, not wrong. Setting `core.trustctime=false` on the broker's own git calls would avoid it; not done here.

## Platform evidence

Cited by name. Where a document is not available on this host the item says so; none of it is quoted.

macOS (read on this host, `man 2 chflags`, `man 1 chflags`, `man 2 fcntl`, `man 2 stat`):

- chflags(2): `chflags`, `fchflags` and `fchflagsat` set flags on a path or descriptor; `UF_IMMUTABLE` is described as the file may not be changed; the owner or the super-user may set or unset `UF_IMMUTABLE`, `UF_APPEND`, `UF_OPAQUE` and `UF_HIDDEN` (and `UF_NODUMP`); `SF_ARCHIVED`, `SF_IMMUTABLE` and `SF_APPEND` only the super-user; `SF_DATALESS` and `UF_COMPRESSED` are internal and modifying them is undefined; `EPERM` when the effective user is neither the owner nor the super-user; `fchflags` fails with `EINVAL` on a socket.
- chflags(1): `uchg`/`uchange`/`uimmutable` and `nouchg` are "owner or super-user only" in the keyword list; `ls -lO` shows flags; the BUGS section says only a limited number of utilities are chflags-aware (they may report odd errors instead of "immutable").
- stat(2): `st_flags` is part of `struct stat`; `fstat` on the verified descriptor reads it.
- fcntl(2): `F_FULLFSYNC` does `fsync` and then asks the drive to flush; used for journal durability on macOS.
- flock(2): advisory lock on an open file, released when the descriptor closes or the process dies.
- Not documented in those pages, therefore claims to prove by test, not assert: that an immutable file refuses write/truncate/unlink/rename with `EPERM`; that an immutable directory refuses creating, linking, removing and renaming entries (and `mkdir`); that `fchflags` changes ctime and not mtime; that setting or clearing flags is allowed inside an immutable parent; that reading and `openat` through an immutable directory are unaffected. These are BSD/XNU vnode behaviours; the macOS tests below are their proof.
- The owner can always clear the flag (`chflags nouchg`), hence the A-B-A non-guarantee.

Windows (Microsoft Learn; not reachable from this host, so each item is the document to re-read, not a verified quote):

- "File Attribute Constants": `FILE_ATTRIBUTE_READONLY` is for files and is not honored on directories; cleared with `SetFileAttributes` (needs `FILE_WRITE_ATTRIBUTES`).
- "File Security and Access Rights" and "Access Rights and Access Masks": `FILE_WRITE_DATA` is `FILE_ADD_FILE` on a directory, `FILE_APPEND_DATA` is `FILE_ADD_SUBDIRECTORY`, `FILE_DELETE_CHILD`, `FILE_WRITE_ATTRIBUTES`, `FILE_WRITE_EA`, `DELETE`; deleting a file is allowed by `DELETE` on it or `FILE_DELETE_CHILD` on its parent, so both are denied.
- "How DACLs Control Access to an Object", "Access Control Lists (ACLs)" and "Order of ACEs in a DACL": ACEs are evaluated in order; explicit deny ACEs come before explicit allow ACEs, which come before inherited ones; "How AccessCheck Works" and "Well-known SIDs" (S-1-3-4 `OWNER RIGHTS`): implicit `READ_CONTROL` and `WRITE_DAC` for the owner unless an `OWNER RIGHTS` ACE is present.
- "SetEntriesInAclW function": merges explicit entries into an existing ACL in canonical order (denies first).
- "GetSecurityInfo function" and "SetSecurityInfo function" (aclapi.h), "SetNamedSecurityInfoW function": `DACL_SECURITY_INFORMATION`, with `PROTECTED_DACL_SECURITY_INFORMATION` or `UNPROTECTED_DACL_SECURITY_INFORMATION` to set or clear inheritance protection; setting a DACL propagates inheritable ACEs to children and re-derives inherited ACEs from the parent. Whether an `INHERITED_ACE` entry in a supplied DACL is dropped and re-derived (as this design relies on when restoring an unprotected DACL) is the one behaviour to confirm on the Dell; the restore's read-back-and-compare fails closed if it is wrong.
- "Security Descriptor String Format" and "ACE Strings": SDDL carries ACEs with their flags (`ID` inherited) and the DACL control letters (`P` protected, `AI` auto-inherited).
- "LockFileEx function": a lock range may extend past end of file; "MoveFileExW function": `MOVEFILE_WRITE_THROUGH`; "Privilege Constants": `SeRestorePrivilege`, `SeBackupPrivilege`, `SeTakeOwnershipPrivilege` bypass the DACL.

## Failure paths

| Where | What happens |
|---|---|
| Switch off (default) | Today's snapshot path; no journal directory is created. |
| Host without a barrier (Linux) | `RK_SOURCE_FREEZE_UNSUPPORTED`, nothing frozen, nothing spawned. |
| Admission, repository has an unrestorable journal | Retry restore now; still failing: `RK_SOURCE_FREEZE_UNRESTORED` naming paths, before the job exists. Same check at START and at every new freeze. |
| Scope refused (link, nested repo, non-UTF-8, too many, `git ls-files` fails) | `RK_SOURCE_FREEZE_REFUSED`, nothing frozen, nothing spawned. |
| Plan journal cannot be written | `RK_SOURCE_FREEZE_REFUSED`; nothing was mutated (the plan precedes every mutation). |
| An intent line cannot be written, or the barrier does not apply on path k (not the owner, filesystem refuses, NULL DACL), or a path was replaced after planning | The applied paths are restored, then `RK_SOURCE_FREEZE_REFUSED` naming the path; if that restore is incomplete, `RK_SOURCE_FREEZE_UNRESTORED` instead. |
| Another freeze of the repository is live | Same broker: the second job waits on the repository lock (cancellable). Another process: `RK_SOURCE_FREEZE_REFUSED`. |
| Bind fails (tree id, `all=` digest, declared input) | Unfreeze, `RK_CHECK_ERROR`, nothing spawned. |
| New non-ignored file created during the compile | Allowed by the platform; detected by the bind at the end (tree id); `RK_SOURCE_FREEZE_BREACHED`, result discarded. |
| Cancel while waiting for the lock or while the freeze runs | `RK_QUEUE_CANCELLED`; a freeze that finishes on its blocking thread is dropped, which restores it. |
| Error between freeze and spawn, spawn failure, panic | `Held` drops and restores. |
| Compile exits non-zero | Verify and restore still run; recorded in `check.atStart.inPlace`; the job fails as usual. |
| Compile exits zero, barrier cleared or size/mtime/identity changed or tree/digest/inputs differ | Restore, then `RK_SOURCE_FREEZE_BREACHED`; the result is not reported as checked. |
| Process tree not confirmed reaped | Treated as an uncertain writer: breached; restore still runs. |
| Recovery finds a journal path replaced between lock and read, or cannot list a directory | Listed in `RecoveryReport.errors` with its path; nothing is acted on; the repository is refused with `RK_SOURCE_FREEZE_UNRESTORED` naming it. |
| Restore leaves a path frozen | Journal phase `unrestored` lists it; receipt `inPlace.restore.unrestored`; a zero-exit job fails with `RK_SOURCE_FREEZE_UNRESTORED`; the repository is refused until restored; retried at admission, broker start and `--recover-source-freeze`. |
| Path gone or replaced while frozen | Reported as an anomaly; a replaced object is left alone; not a restore failure. |
| Broker dies at any step | Next start restores every non-final, unlocked journal before serving; torn tail ignored; unreadable journal refuses the repository and is never skipped or deleted. |
| Journal root (the external root) not available | The freeze is refused; nothing can be recovered until it is back, which is also when the broker serves again. |

Admin entry point: `rustright-broker --recover-source-freeze <external root> [--repo <path>]` prints a JSON report and exits non-zero while anything is unrestored or unreadable; it leaves a live broker's freeze alone (the journal lock).

## Test plan (for review before any live-host use)

Nothing below has been run. "Any host" tests use the production walk, journal, ordering and recovery over a real temporary directory with an in-memory barrier (`source_freeze::testing::MemoryBackend`).

| Claim | Test | Runs on |
|---|---|---|
| Scope is exactly listed paths, declared subtrees and their directories to the root; never `.git`, ignored paths | `source_freeze::tests::the_scope_is_...`, `a_listed_name_missing_from_disk_...`, `names_that_escape_...` | any host |
| Links, junction stand-ins, submodules, nested repos are refused and never followed | `a_link_in_scope_is_refused_and_never_followed` (unix), `a_submodule_or_nested_repository_is_refused`, broker `a_link_in_scope_is_refused_and_nothing_is_frozen` | unix; macOS for the real-flag variant |
| Plan and intent are journaled before every mutation | `the_plan_and_an_intent_are_journaled_before_every_mutation` (reads the journal from inside each freeze call) | any host |
| Files before directories, directories deepest first | `files_are_frozen_before_directories_and_directories_deepest_first` | any host |
| Exact pre-existing state returns, including `UF_HIDDEN`, `UF_NODUMP`, a pre-existing `uchg` | `every_pre_existing_flag_bit_comes_back_exactly`, `a_path_that_was_already_immutable_...` (real), memory-backend crash test (0x8000) | macOS (real), any host (model) |
| Interruption after k of N is restored in full by recovery before the repository is used | `a_crash_after_k_of_n_...` (k = 0,1,3,6,8 of 9, a panic mid-freeze), `a_new_freeze_restores_a_dead_ones_leftovers_first`, `startup_restores_...` | any host |
| Restore failure keeps the path in the journal and refuses the repository with the typed code | `a_path_that_cannot_be_restored_stays_in_the_journal_...`, broker `a_freeze_that_cannot_be_undone_refuses_...` | any host |
| Torn tail ignored, corruption refuses | `the_journal_is_a_whole_plan_or_nothing_...`, `an_unreadable_leftover_journal_refuses_...` | any host |
| A live freeze is never restored by recovery or shared | `a_live_freeze_is_never_restored_...`, `in_place_compiles_of_one_repository_take_turns`, e2e `two_in_place_compiles_...` | any host (flock on unix) / macOS e2e |
| Directory-barrier capability: write, create, mkdir, rename, unlink fail in frozen directories too (not the broker's rule) | `mac_real::a_frozen_tree_refuses_...` (uses `freeze_with(.., true)`) | macOS |
| Broker rule: tracked-file write/rename/unlink fail; ignored files and directories (`dist/`, test output, logs) can be created inside tracked directories; reads work; mtime unchanged | `mac_real::with_files_only_...`, e2e `the_compile_runs_in_the_primary_checkout_with_its_source_frozen_...` | macOS |
| Only files are in the plan and carry the barrier by default | `by_default_only_tracked_files_carry_the_barrier_...`, `in_place::tests::a_bound_freeze_holds_exactly_the_gated_source_...` | any host |
| A new non-ignored file is detected; an ignored output in a tracked directory is allowed | `in_place::tests::an_ignored_output_inside_a_tracked_directory_is_allowed_...`, e2e `a_new_tracked_looking_file_created_during_the_compile_is_a_breach` | any unix / macOS e2e |
| A moved tracked directory is reported by verification and is an anomaly, not a restore failure | `a_tracked_directory_moved_away_is_reported_...` | any host |
| Recovery locks first, reads through the locked handle, and a replaced path is an error (never applied, never clean) | `a_freeze_that_finishes_while_recovery_decides_...`, `a_journal_path_replaced_between_lock_and_read_...`, `a_journal_that_is_final_when_recovery_locks_it_...` | any host |
| An unlistable root, repository directory or entry refuses; an absent root is clean | `an_absent_journal_root_...`, `a_journal_root_that_cannot_be_enumerated_...`, `a_repository_directory_that_cannot_...`, `a_permission_denied_...`, `an_entry_whose_name_...` | any host (last two unix) |
| Cleared flag during the compile fails closed; the silent A-B-A set-back is the documented gap | `mac_real::a_flag_cleared_during_the_compile_...`, e2e `a_flag_cleared_during_the_compile_discards_...`, memory `a_cleared_barrier_or_a_changed_file_fails_verification` | macOS, any host (model) |
| Tree/digest/input mismatch after the freeze is refused before spawn and nothing stays frozen | `in_place::tests::a_tree_that_is_not_the_checked_one_...`, `bytes_that_differ_...` | any unix host |
| An uncertain writer discards the result | `in_place::tests::after_the_compile_...`, e2e `a_compile_whose_process_tree_is_not_confirmed_gone_...` | any unix / macOS e2e |
| Switch off leaves the snapshot path and writes no journal | e2e `with_the_switch_off_...` | any unix host |
| Unsupported host refuses with the typed code and runs nothing | e2e `a_host_without_a_write_barrier_...` | unix, not macOS |
| `compileInPlace` validates (boolean, default false, null reads default) | `config_tests::check_admission_ships_on_and_validates` | any host |
| Windows: deny ACE blocks write/create/mkdir/rename/delete; exact DACL (explicit and inherited ACEs) comes back; protected DACL stays protected | `windows_real::*` in the policy crate | **real Windows only; none of the Windows code has been compiled** |

Not covered by any test here, to establish live on a throwaway clone before enabling (retired at contract step 8: the throwaway-clone trial is not a procedure, BROKER-CONTRACT.md §12): that the real RightKit gate and cargo (with `--locked`) run clean against a frozen checkout; that a freeze/restore cycle leaves the warm target fresh (no rebuild); wall time and journal cost on a repository of the RightKit app's size; Spotlight, Time Machine and Finder interaction with `uchg`; `kill -9` of the broker mid-freeze followed by a restart on a real checkout; Windows behaviour of inherited-ACE restore and propagation cost on large trees.

## Consequences

- One new host switch and one new way for a repository to be refused (`RK_SOURCE_FREEZE_*`); receipts gain `check.checkedBytes` and, in place, `check.atStart.inPlace`.
- Admission still captures the snapshot and runs the gate against it (the verdict logic is unchanged); in-place mode then compiles elsewhere. Skipping the snapshot capture for in-place repositories is a later optimisation, not done here.
- In-place compiles of one repository are serialised. Sharing one freeze among concurrent jobs that bind to the same tree (reference counting) is a later option.
- The freeze is taken just before the spawn loop and held until the process tree is reaped and verified, so a wait inside it (an enrolled root's consume gate) or an index-refresh retry keeps the source frozen for that time. Moving the freeze to just before the spawn call would shorten it at the cost of a wasted consumed start when the freeze fails.
- The mode must never be described as "checked bytes equal compiled bytes" without the A-B-A qualifier above.
