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

`native` runs the Go unit tests (the scope test with the line cap and the
standard-library-only rule among them) and every acceptance test. `Every fix is held by its test` breaks
each fix in a copy of the source and fails if its test still passes.

No push starts the workflow (the owner's design of 10 December 2026). It runs
only when `gate ci . --to ci` sends it, after Class A and the local compile have
passed, for a commit already on GitHub in a public repository. Whether main's
protection should require these checks, given that no push starts them, is the
owner's to decide at checkpoint 6.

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
/qualification-gate/sample-app/            @OWNER
/qualification-gate/RECEIPTS.md             @OWNER
/qualification-gate/HANDOFF.md              @OWNER
```

The file is not added yet. It would start asking for reviews on every pull request
that touches these paths, and it does nothing to block a merge until rule 2 is on.

## 4 and 5. Keys and an independent verifier: withdrawn

These sections described the receipt key folder, enrolment, signed owner step
lists and the second verifier of signed receipts. All of that was taken out of
the gate on 10 December 2026, under the owner's design of that day: no signing in
the build or in CI (`DECISIONS.md`, "Three commands, no signing"). Their text is
in this file's history up to commit `e3a2aed`.

What holds a step list now is the standard check (Rev 5, F3): with
`<GATE_HOME>/floor.json` pinned, every commit's `gate.json` must run the shared
Class A check as pinned, or it is refused before anything runs
(`ARCHITECTURE.md`, "Step lists"). Owner-held lists were taken out the same day.

## 6. What the owner does, in order

1. At checkpoint 6, decide how rule 2 reads a run that no push starts (section 1), then apply it.
2. Add the code-owners file (section 3) with the owner's account.

