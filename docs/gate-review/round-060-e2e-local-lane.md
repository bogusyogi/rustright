# Round 60 local E2E recovery

26 December, 13:42 IST. Published 0.6.39 invoked the local Linux suite. No hosted CI.

- `255f2cf`: the Gate package ended with 20 failures. Process samples show the E2E package was still alive. Both leftover journey directories were for the duplicate-request test and lacked any fake watcher data. The fixture declared `src.txt` but wrote a different file, and its wait ignored child exit. `73f8fce` makes the files agree and reports an early child exit; the duplicate assertions are unchanged.
- `73f8fce`: the Gate package again reported 20 failures. The separate E2E package did not return a terminal result. The former duplicate-request directories were gone. Their absence does not establish a pass because package output was buffered.
- The two remaining fixture directories belonged to the package-wait journey. Before either fixture's holder reached its compile marker, it recorded a lock fault opening an account-wide queue ticket. The account-wide queue is outside the cloud runner's writable workspace, and the queue directory was absent. This does not establish an application fault. `b2f2292` switches the fixture's two waits to existing child-aware guards, preserving the assertions without turning an early exit into a long silent wait. This change has not been rerun.
- CI reviewer localized both waits from retained fixture evidence. The pipeline reviewer prepared a three-line staging timeout patch, not integrated because no free lines were verified. Fetch reviewer sized its scope-limited stream design at about 31 lines, not integrated. No fresh discovery round.

Do not start another identical full run without checking the compile lane prerequisite. Keep missing E2E results distinct from both a pass and a proved product bug.
