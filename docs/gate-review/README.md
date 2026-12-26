# Gate review rounds and repair log

The one integration branch is `integration/stage3-proof-scope`. Independent reviewers inspect the same frozen commit/tree. Record their assigned scope, evidence, outputs and review limitations individually. Code and tests land on this branch only; the local checks use a disposable Gate store. A test-only edit is not a production fix, and an apply check is not a runtime pass.

For each round, record exact baseline and resulting commits and trees, each reviewer's assignment and outcome, the test and implementation commit or unresolved reason for every validated issue, production line count, and actual receipts (negative, positive, not run, or inconclusive). Explicitly distinguish repeated observations from new issues and fixture failure from product behavior. Close an issue only after the integrated fix passes its original negative witness and positive controls; name platform gaps. Report round completion to the owner with an integrated result and open items. Never start hosted CI until one full round on the same integrated candidate finds zero validated issues. No review-count target substitutes for that criterion.

- [Historical round register](historical-rounds.md): available contemporaneous records; older rounds do not contain every individual reviewer assignment and reply. Missing provenance is not inferred.
- [Round 59 and 60 reviewer and integration log](round-059-060.md)
- [Round 60 local Linux failure inventory](round-060-linux-failures.md)
