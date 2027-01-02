# Rust test admission

Owner decision, 2 January 2027. Go is the default for tests & journeys. Existing and new Rust tests require explicit recorded owner approval. No grandfathering, temporary fallback, size threshold, workspace exemption or approval by an agent. A refused build stays refused. Do not delete, ignore, rename, hide or skip coverage to get a pass.

## Before asking the owner

Try the narrowest real product boundary in Go. Exercise a CLI, service, storage contract, existing binding or private managed desktop surface. Drive the implementation itself. Reimplementing its logic in Go, wrapping cargo test or exporting production internals just for a test is unacceptable.

Only request an exception for a **specific property that cannot be demonstrated equivalently from Go**, such as a compiler-enforced trait or lifetime diagnostic, an internal unsafe memory invariant or a Rust-only concurrency property requiring direct instrumentation. A private function alone is insufficient. A deadline, migration workload, familiarity, faster setup, inherited tests, UI testing and ordinary parsing or business rules do not qualify. Correct detector mistakes in Gate instead of seeking approval for a false positive.

## One request per distinct guarantee

Bring the owner the following as one short decision request.

1. Identify repository, exact revision, target OS & architecture, package, test names, source locations and Gate findings including generated steps. List every test the proposed execution would run.
2. State the user-visible risk or technical invariant, a concrete wrong result the test catches and the consequence of losing it.
3. Show the smallest Go alternative considered, actual evidence of its blind spot and why a supported production boundary is inadequate. Explain why a narrower design would not work.
4. Give expected compile and runtime cost, frequency, proposed expiry in UTC, migration owner and removal criterion. Mark unknown costs explicitly.
5. Ask for an explicit yes or no on that scope. Silence, another agent's interpretation and an approval for another revision are not approval.

Preserve the decision in the private owner record. Gate maintainers verify the original decision before encoding its non-sensitive reference, reason, exact test, origin URL without credentials, full commit, OS/architecture, exact finding and expiry in rustTestDecisions. One entry per finding, including commands. Reject a shared harness if it would execute any unapproved tests. No wildcard, app-controlled setting, local approval file or CLI switch. Redeploy the reviewed signed Gate. The initial list is empty. A changed revision, unmatched host or expired record is refused. Remove revoked records and replace installed versions promptly. This is a compiled policy, not an online revocation service.

## Boundaries

Gate checks the selected repository snapshot, including unselected workspaces, before ordinary preflight, builds, checks, campaign or CI dispatch and before returning stored proof. It checks the broker plan again. It also checks dry-run plans. Lock maintenance alone grants no pass. A preflight stage with ordinal zero is language admission. Normal preflight attempts start at one. An admission pass says nothing about the remaining checks.

The rule recognizes Rust integration sources, attributes, common macros, documentation fences, Cargo targets, test commands in resolved steps & common script forms. It can conservatively refuse an ambiguous test plan. Generated code, arbitrary scripts and commands outside Gate cannot be proven safe by source matching. Treat undiscovered tests as violations and improve detection. No claim of OS-level prevention. A build must retain the distinct behavior in real Go assertions before removing a Rust suite. No test waiver changes private QA isolation or release requirements.
