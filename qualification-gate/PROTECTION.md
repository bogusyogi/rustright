# Independent protection (handoff item 6): prepared, not applied

Written 7 December 2026 at `69b53bf`; section 4 updated the same day for the owner's decision (`DECISIONS.md` G6). Nothing here has been applied. Branch
protection, required checks, code owners and keys are the owner's to set, and
nothing is authoritative before checkpoint 6. Agent admin access is not
independent assurance, so none of this is done with the agent's access.

## 1. Required checks

The qualification workflow (`.github/workflows/consolidated-gate-qualification.yml`)
reports seven checks. All seven are the required set:

```
native (ubuntu-24.04)
native (windows-latest)
native (macos-latest)
Sample workspace through Gate (ubuntu-24.04)
Sample workspace through Gate (windows-latest)
Sample workspace through Gate (macos-latest)
Every fix is held by its test
```

`native` runs the Go unit tests (the scope test with the 7,100-line cap and the
standard-library-only rule among them) and every acceptance test, including
RightKit's own verifier on a real receipt. `Every fix is held by its test` breaks
each fix in a copy of the source and fails if its test still passes.

The workflow runs only on pushes to the qualification branch today. Before main
requires these checks, the workflow also needs `pull_request: branches: [main]`.
That is a one-line change, made with the cutover, not before.

## 2. Branch protection for `main` (for the owner to apply at checkpoint 6)

```
gh api -X PUT repos/bogusyogi/rustright/branches/main/protection --input - <<'EOF'
{
  "required_status_checks": {"strict": true, "contexts": [
    "native (ubuntu-24.04)", "native (windows-latest)", "native (macos-latest)",
    "Sample workspace through Gate (ubuntu-24.04)",
    "Sample workspace through Gate (windows-latest)",
    "Sample workspace through Gate (macos-latest)",
    "Every fix is held by its test"]},
  "enforce_admins": true,
  "required_pull_request_reviews": {"require_code_owner_reviews": true,
    "required_approving_review_count": 1, "dismiss_stale_reviews": true},
  "restrictions": null,
  "allow_force_pushes": false,
  "allow_deletions": false,
  "required_linear_history": true
}
EOF
```

`enforce_admins` is what stops an agent with admin access from merging past
the checks.

## 3. Files only the owner approves (code owners)

These files define what "green" means. A change to them changes the evidence, so
they need the owner's review, not only green checks. Proposed `.github/CODEOWNERS`,
with the owner's GitHub account in place of `OWNER`:

```
/.github/                                   @OWNER
/qualification-gate/src/scope_test.go       @OWNER
/qualification-gate/acceptance/             @OWNER
/qualification-gate/sample-app/qualify.py   @OWNER
/qualification-gate/RECEIPTS.md             @OWNER
/qualification-gate/HANDOFF.md              @OWNER
```

The file is not added yet. It would start asking for reviews on every pull request
that touches these paths, and it does nothing to block a merge until rule 2 is on.

## 4. Keys outside paths the agent can write

Today the receipt key and the enrolment mark are in `<GATE_HOME>/attestation`
(`RECEIPTS.md`, "Enrolment"). The gate reads them from there, and the account
that runs builds can write there. An agent on that account could delete the key,
in which case every job is refused (`no-receipt-key`, tested). It could not sign as
the owner, because the owner's key is not on the machine. But it could replace the
gate key with its own, so its receipts would no longer verify against the owner's pins.

The owner chose the key path set at install time (`DECISIONS.md` G6). It is
built (commit recorded in `HANDOFF.md`) and is applied only at checkpoint 6:

- Build the gate for the machine with
  `go build -trimpath -ldflags "-X main.keyDir=<folder>" -o <gate> .`, where
  `<folder>` is outside the gate's home: for example `/etc/rustright-gate` on
  Linux, `/Library/Application Support/RustRight Gate` on macOS,
  `C:\ProgramData\RustRight\Gate` on Windows. The program itself is installed
  where only an administrator can write it, since the path is in the program.
- The administrator creates the folder and runs `gate enrol` as administrator.
  The key and the enrolment mark go into the folder, and the pins are printed.
- The administrator makes the folder and the key readable, not writable, by the
  account the gate runs as (Unix: owner root, group of the gate account,
  folder 0750, `key.json` 0640; Windows: an ACL that gives that account read and
  nothing else, inheritance off). The gate account is not an administrator.
- The gate then signs only while it cannot write that folder (it tries to create
  a file there), and counts the machine as enrolled whatever its home says, so a
  deleted key refuses every job. Tested by
  `SignedReceipts.test_a_key_folder_set_at_install_is_used_only_when_the_gate_cannot_write_it`
  (run on every push as an ordinary user) and the unit test
  `TestAKeyFolderTheGateCanWriteIsNotSignedFrom` (mutations
  `key-folder-the-gate-can-write`, `key-folder-not-enrolled`).

Still open on this path: the leases folder and the owner-key-seen mark are in
the gate's home. A lease only lets a step compile or sign inside a job the gate
started; the owner public key can already live outside the home
(`GATE_OWNER_KEY`).

A consumer is protected only if it pins the key id the owner recorded at
`gate enrol`, not whatever key the machine presents. RightKit's verifier already
takes the pins from the caller.

## 5. An independent verifier

Two implementations of the verifier exist. One is `gate verify-receipt` (Go, in
this repository). The other is RightKit's `packages/release/receipt-signature.mjs`
(JavaScript, written separately, before the Go gate). CI runs the second on every
push (`AcceptedByRightKit`). A defect in the Go signing code that the Go verifier shared would still be caught by RightKit's verifier.

Approval of step lists already uses a key the gate never holds privately. When an owner public key is
installed (`<GATE_HOME>/owner.pub`, or `GATE_OWNER_KEY` so it can live where agents cannot write),
an owner step list is used only with a valid `<list>.sig` beside it. Once a key has been seen, losing
it never turns the check off (`TestASignedOwnerListIsRequiredOnceAKeyIsInstalled`,
`TestALostOwnerKeyNeverTurnsTheCheckOff`). The owner signs offline. Setting `GATE_OWNER_KEY` to a
path the agent account cannot write is part of step 3 below.

## 6. What the owner does, in order

1. At checkpoint 6, add `pull_request` for `main` to the workflow, then apply rule 2.
2. Add the code-owners file (section 3) with the owner's account.
3. Install each machine with the key folder (section 4) and enrol it as administrator.
4. Record each machine's pins (`keyId`, `publicKey`, `host`, `brokerDigest`) in
   the consumers' configuration, never read back from the machine itself.
