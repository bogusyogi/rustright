# Gate failure catalogue: freeze and change rules

L242 records the loss of a regression suite without making Gate fail. `failures.csv` is the shipped Gate-side catalogue, not a proof register. The 440 IDs present at RustRight `429e900d12fb6920118a8ea41d26f1da402faf40` form the first immutable cohort. `required-failure-ids.txt` lists them independently of the live CSV. The guard checks the complete ID set, not a minimum size, and authenticates each immutable cohort against a checked-in content digest so a matching deletion from both files cannot escape the test. This is an integrity check, not a security boundary against a change to the test itself.

- **Add:** Review the authoritative observation and assign its stable ID. Add the CSV row and append the reviewed IDs in a new sorted cohort to the roster without editing any earlier cohort. Append a count and SHA-256 for the new cohort to `failureIDPins`; the input is the IDs separated by LF with one final LF. Record the owner decision, source anchor, and intended test bindings in the change record. A name is not a binding or pass.
- **Supersede:** Never delete or reuse an old ID. Retain its catalogue row and frozen roster entry, append a new ID only when there is a genuinely new observation, and record the old/new IDs (or retained ID when only the witness changes), reason, owner approval reference, prior witness and replacement assertions in a checked-in supersession entry below. The old row can point to the successor's witness only if it still asserts the old obligation; otherwise keep an explicit unresolved coverage gap in the evidence ledger. An approved supersession is not execution evidence and never reduces the historical count. Preserve D9 evidence before removing a frozen test.
- **Review:** Reject any modification of an existing cohort or its pin, dilution of historical obligations, or external witness being credited by this guard. Require coverage-owner review for any change. Test names in Gate source are only static references; `release`, `rules` and `legion` are external/unbound here even when the CSV's references are nonempty. Current pass/fail requires the applicable test actually ran against the candidate with checked evidence.

## Supersession entries

None. The first cohort is unchanged by the L242 fix.

## Scope

The first cohort is **440 shipped RustRight IDs**, not the complete acceptance universe. The separate authoritative inputs have **292 archive observations** and **411 official Orthic IDs**, and their union with the Gate catalogue has **444 IDs**. Official IDs L321, L322, L326 and L328 are missing from the shipped catalogue: they are explicitly unresolved, not silently waived by this freeze. Their admission, the 33 Gate-only rows and the seven differing shared rows require separate scope and witness disposition. Nothing in this guard marks the release, rules, Legion or native product journeys as executed.
