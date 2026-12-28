# Round 60: Linux failure baseline

Exact candidate: `d8207c9b65984e33598ba1ac474f0a5c117f70e6`. Local cloud Linux, not hosted CI or a device release qualification. Build and vet passed; the logged Go test package failed. This inventory names 38 failure labels, not 38 independent defects. Candidate, original log and patches are preserved.

Closure: reproduce the intended reason; check contract, fixture and positive control; integrate the smallest patch; retest on the integrated revision. A statically applied patch is not a pass. Hosted CI stays off until a six-reviewer round has zero validated issues.

| # | Recorded failed test | Reported duration | State |
|---:|---|---:|---|
| 1 | `TestRemoteClaimRefusesUnverifiableLiveLease` | 0.00s | Untriaged in this register |
| 2 | `TestStoredBuildStatusTellsFailedFromNeverRun` | 0.00s | Untriaged in this register |
| 3 | `TestCargoFetchRequiresTheSelectedRegularPinBytes` | 0.15s | Untriaged in this register |
| 4 | `TestFetchDeadlineBoundsInitialManifestCheck` | 0.07s | Untriaged in this register |
| 5 | `TestFetchDeadlineBoundsRepositoryDiscovery` | 5.05s | Untriaged in this register |
| 6 | `TestFetchDeadlineBoundsExplicitCheckoutPin` | 5.06s | Untriaged in this register |
| 7 | `TestFetchDeadlineBoundsDefaultDiskFingerprint` | 5.10s | Untriaged in this register |
| 8 | `TestFetchDeadlineBoundsCommittedPlanBlobRead` | 14.10s | Untriaged in this register |
| 9 | `TestForegroundCancellationBindsTheHeldLeaseBasename` | 0.00s | Untriaged in this register |
| 10 | `TestClaimTreatsMisplacedHeldReceiptAsUnknownScope` | 0.00s | Untriaged in this register |
| 11 | `TestForegroundJSONDoesNotClaimPassAfterFinalReceiptFault` | 1.01s | Untriaged in this register |
| 12 | `TestGateToolsOmitEquivalentNativeShimPaths` | 0.00s | Untriaged in this register |
| 13 | `TestGitImmutableMemoDoesNotPinAHexPrefixBranch` | 0.03s | Untriaged in this register |
| 14 | `TestGitImmutableMemoAcceptsOnlySingleExactObjectSelectors` | 0.00s | Untriaged in this register |
| 15 | `TestGoReadinessKeepsARelativeMachinePATHSelectionAcrossTheWorkspaceCWD` | 0.02s | Untriaged in this register |
| 16 | `TestPnpmFetchStagesOnlyTheSelectedCommittedLocalSettingIncludes` | 0.03s | Untriaged in this register |
| 17 | `TestCargoRetainedOutputProofRequiresUnchangedBytes` | 0.00s | Untriaged in this register |
| 18 | `TestReleasedCargoVerdictCannotStandInForNativePathEvidence` | 0.01s | Untriaged in this register |
| 19 | `TestExplicitRustcCannotBorrowLegacyRetainedCompilerProof` | 0.07s | Untriaged in this register |
| 20 | `TestRetainedTestsProbeCargoCompilerOverride` | 0.01s | Untriaged in this register |
| 21 | `TestRetainedHostTupleDoesNotBorrowLegacyRuntimeLookup` | 0.08s | Untriaged in this register |
| 22 | `TestRustFingerprintBindsSelectedBinaryBehindUnchangedRustupProxy` | 0.00s | Untriaged in this register |
| 23 | `TestRetainedWindowsEnvironmentDoesNotBorrowLegacyEvidence` | 0.05s | Untriaged in this register |
| 24 | `TestRustNestedCompletionCannotQualifySeparateAbortedProgram` | 0.00s | Untriaged in this register |
| 25 | `TestToolchainPinRejectsSelectedSymlinkInsteadOfStagingItsTargetName` | 0.03s | Untriaged in this register |
| 26 | `TestScopeOnlyTheTimeCapStopsAStep` | 0.00s | Untriaged in this register |
| 27 | `TestExpiredStageDoesNotStartAnotherCopyOrManifest` | 0.03s | Untriaged in this register |
| 28 | `TestDistinctStagedOutputsKeepDeclarationOrder` | 0.01s | Untriaged in this register |
| 29 | `TestRepeatedStagedOutputIsCopiedAndListedOnlyOnce` | 0.01s | Untriaged in this register |
| 30 | `TestStagedGoWorkspaceMayNotDeclarePerWorkspaceSetup` | 0.00s | Untriaged in this register |
| 31 | `TestKeepEarlierRejectsDuplicateRosterWithoutDroppingIndependentDonor` | 0.00s | Untriaged in this register |
| 32 | `TestKeepEarlierDoesNotPromoteIncompleteDonorWorkspaces` | 0.00s | Untriaged in this register |
| 33 | `TestForegroundSuccessRequiresItsTerminalReceipt` | 2.02s | Untriaged in this register |
| 34 | `TestRetainedTestsUseSelectedRustTargetLibraryDirectory` | 0.01s | Untriaged in this register |
| 35 | `TestWaitSpendsOneBudgetAcrossMissingLabels` | 4.05s | Untriaged in this register |
| 36 | `TestWorkspaceTagKeyFollowsExactWhitespacePrefixedBuildScriptPath` | 0.03s | Untriaged in this register |
| 37 | `TestMissingSelectedBuildScriptBlobCannotEraseTagDependency` | 0.02s | Untriaged in this register |
| 38 | `TestNativeLauncherWithNoTimeDoesNotStartOrCreateStepLog` | 0.00s | Untriaged in this register |

## Single integration branch checkpoint

Branch `integration/stage3-proof-scope` now at local commit `fd4a3d7ed5d6cf15aee59e87c2691c35c7c1a19c`, tree `30607c86e90709a8e802fc89ca0f2a8a4a50ee90`. Retain `d8207c9` as the pre-fix evidence baseline. No new branch or push.

Integrated: live lease admission and held receipt ownership (CI/OS), no-time process preparation (OS), equivalent environment and watcher consolidation as line offsets, and the eight test-fixture issues identified in R60 (four invalid stage selector fixtures, one target argument expectation, one manifest discovery fixture, Class A omission across three staging controls, and one stored-build fixture using the real receipt writer). Formatting and diff checks only; no runtime pass credited. Exactly 11,081 production lines.

Still staged for this same branch, not counted as integrated: staging deadline/cancellation and order/duplicate staging, authenticated Stage 2 exact bytes and complete Stage 3 donor roster, truthful terminal status after receipt faults and shared wait deadline, Git selector/tool discovery/pin and fetched blob deadline, selected Rust compiler and artifact identity, and exact hosted CI receipt retention. Some have prepared diffs that need reviewed line offsets; others need fixes. No fresh discovery round, no CI, no candidate release. Retest the integrated candidate locally through published Gate, preserving the initial log, then reconcile each recorded failure with its exact post-fix outcome.
