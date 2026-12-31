# Gate history audit for 0.6.45

The second report contained 190 commits outside the five-day ledger. The original 18 historical replays & 329 catalogue rows did not establish coverage of those commits.

## What was checked

[Commit matrix](audit.csv) covers 190 unique commits. Each row includes the full SHA, parents, subject, first-parent patch digest, changed production files, added test names & disposition. There are 117 revisions with probes, 19 related changes, 15 without an independent defect & 39 merges with empty combined diffs. An empty combined diff says Git showed no change common to the comparison against every parent. It cannot rule out integration faults.

[Catalogue crosswalk](catalogue.csv) links 52 additions to the Gate-owned failure list to checks. Commit 2e11df14 restored older coverage. H145 verifies 382 IDs & nonempty witness fields in that snapshot. The 255 restored Gate-owned entries are not 255 newly discovered failures. H145a–H145l check specific code changes in the same commit.

[Probe matrix](probes/cases.csv) contains 169 checks against 115 distinct broken snapshots & 117 fix revisions. Multiple checks can exercise one fault. The count is a probe count. It does not establish 169 unique root causes or exclude unrecorded failures.

| Evidence | Mac | Dell | Union |
|---|---:|---:|---:|
| Go probes & selected journey steps | 35 | 33 | 36 |
| Source, catalogue, documentation & fixture contracts | 133 | 133 | 133 |
| Applicable checks passing at a2bb151d | 168 | 166 | 169 |

H037n0 uses a FIFO to reproduce a disk lock fault. H051a exercises Unix process groups. H181 uses a quoted shell assignment. All three ran on macOS. H108 uses Windows `set` syntax & ran on Dell. No skipped platform counts as a pass.

## Reading the results

- [Replay records](evidence.csv) contain 1,002 outcomes. Each applicable host and case has a named failure on the broken revision, a pass on the fix & a pass at 050864f9. H349 uses 42b9b5d4 as an earlier reproducer because the immediate parent lacks the relevant lint implementation. A missing source file or unrelated compilation failure cannot establish that failure.
- [Branch verification](verification.csv) contains all 334 applicable passes on a2bb151d2139864913afab7670ba368c641b1e53. Gate job IDs identify native runs. Source checks run under Python and have no Gate job ID.
- [Legion replay](legion.csv) records 507 expected results for the [frozen register](register.json) at a2bb151d. Each case ran on one applicable host, Mac except H108. Parallel batches used separate Legion results directories. These are aggregated observations across batches. The two-host evidence comes from the separate replay runner.
- The 36 behavioral checks comprise 30 Go probes & six named journey steps. Some reuse a historical red test or transplant its assertions. A source contract detects a particular implementation change. It can fail after an equivalent refactor or pass while runtime behavior is wrong. H125a checks the documented checkout policy only. It does not reproduce the release package's ignored-target defect. H115a checks expired steps, H104n1 checks setup error attribution & H117n0 checks automatic lint discovery.
- H030, H031, H031b & H032 pin historical joint compilation. Gate retired it in 64ab91c7 to keep features isolated. H123a & H124a cover the former write block, retired in d1a6108f. Current variants check the replacement policies. These six are historical checks with different present-day assertions.
- Some exploratory whole-journey jobs exceeded their time limits. Their results were excluded. The targeted replays use a bounded fixture for H339, isolated interrupted output for H340 & the prerequisite workspace setup for H345. No full-suite score is inferred from those steps.

## Run

From repository root, use the published Gate release, Python 3.10+ & a clone containing the historical commits. Windows users can invoke Python as `python`. The Legion adapter requires a `python3` command on PATH. Gate must be able to create a temporary project under the machine's primary project directory.

```sh
python3 -B tools/history190/check.py
python3 -B tools/history190/replay.py --out .legion/regression/extra190/local --only H339 H340
python3 -B tools/history190/replay.py --out .legion/regression/extra190/full --jobs 3
legion regression check --register tools/history190/register.json
legion regression replay --register tools/history190/register.json --current HEAD --case H339 --results .legion/regression/extra190/one
```

The replay runner exports each revision to a disposable directory. It uses Gate for compilation & native tests. `--roles current` selects only the current revision. Use `--single` to isolate individual tests. Consolidated qualification runs source contracts, stages the native probes for its existing Go unit step & removes them before running its journey suite. Hosted qualification has its own outcome.
