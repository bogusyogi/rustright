# Round 60 integration retest: Linux

26 December 2026. Published Gate 0.6.39 ran workspace `qualification-gate-src` locally using a fresh scratch state. No hosted CI. Checkout: `0fbea535fba1438b62a409a06190180e68ebea5a`, tree `76d83d1859b6860ccca3b225b00ba451aaecad5b`. Its production and test sources are unchanged from `fd4a3d7ed5d6cf15aee59e87c2691c35c7c1a19c`.

The top-level Go Gate package ended FAIL in 88.741 s. Against the earlier `d8207c9` Linux package log, 15 previously failing labels explicitly passed; 23 still fail, none newly fail. Labels are not counts of unique bugs. Native Rust is not qualified by this run; Cargo was absent from PATH. This is package output, not a passing Gate receipt.

## Six follow-up assignments and outputs

- Cargo: checked actual failing assertions for retained bytes, selected compiler identity and false test attribution; two pin patches apply, two other patches need rebasing.
- CI: checked lease controls and supplied the pending exact Stage 4 linkage patch; found three lines of unrelated-to-validation presentation savings, not enough for that patch.
- Evidence: checked the donor-roster regressions and supplied a roster stack plus candidate offsets; no runtime result for that stack.
- Fetch: checked the manifest fixture and two path controls; initial manifest check now passes, committed blob deadline still fails.
- OS: zero-budget controls now pass. Shared deadline and final failure reporting remain open. Checked the runner for safe offsets and found none.
- Pipeline: checked staging fixtures and candidate staging/de-duplication patches. Stage deadline and duplicate output tests still fail. No safe offset found in staging.

## Previously failed, now explicitly PASS

- TestClaimTreatsMisplacedHeldReceiptAsUnknownScope (0.00s)
- TestDistinctStagedOutputsKeepDeclarationOrder (0.02s)
- TestFetchDeadlineBoundsDefaultDiskFingerprint (5.15s)
- TestFetchDeadlineBoundsExplicitCheckoutPin (5.10s)
- TestFetchDeadlineBoundsInitialManifestCheck (5.09s)
- TestFetchDeadlineBoundsRepositoryDiscovery (5.09s)
- TestForegroundCancellationBindsTheHeldLeaseBasename (1.01s)
- TestNativeLauncherWithNoTimeDoesNotStartOrCreateStepLog (0.00s)
- TestReleasedCargoVerdictCannotStandInForNativePathEvidence (0.02s)
- TestRemoteClaimRefusesUnverifiableLiveLease (0.00s)
- TestRetainedHostTupleDoesNotBorrowLegacyRuntimeLookup (0.08s)
- TestRetainedTestsUseSelectedRustTargetLibraryDirectory (0.01s)
- TestRetainedWindowsEnvironmentDoesNotBorrowLegacyEvidence (0.06s)
- TestStagedGoWorkspaceMayNotDeclarePerWorkspaceSetup (0.00s)
- TestStoredBuildStatusTellsFailedFromNeverRun (0.00s)

## Still FAIL

- TestCargoFetchRequiresTheSelectedRegularPinBytes (0.12s)
- TestFetchDeadlineBoundsCommittedPlanBlobRead (14.12s)
- TestForegroundJSONDoesNotClaimPassAfterFinalReceiptFault (1.01s)
- TestGateToolsOmitEquivalentNativeShimPaths (0.00s)
- TestGitImmutableMemoDoesNotPinAHexPrefixBranch (0.02s)
- TestGitImmutableMemoAcceptsOnlySingleExactObjectSelectors (0.00s)
- TestGoReadinessKeepsARelativeMachinePATHSelectionAcrossTheWorkspaceCWD (0.01s)
- TestPnpmFetchStagesOnlyTheSelectedCommittedLocalSettingIncludes (0.06s)
- TestCargoRetainedOutputProofRequiresUnchangedBytes (0.00s)
- TestExplicitRustcCannotBorrowLegacyRetainedCompilerProof (0.04s)
- TestRetainedTestsProbeCargoCompilerOverride (0.01s)
- TestRustFingerprintBindsSelectedBinaryBehindUnchangedRustupProxy (0.00s)
- TestRustNestedCompletionCannotQualifySeparateAbortedProgram (0.00s)
- TestToolchainPinRejectsSelectedSymlinkInsteadOfStagingItsTargetName (0.03s)
- TestScopeOnlyTheTimeCapStopsAStep (0.00s)
- TestExpiredStageDoesNotStartAnotherCopyOrManifest (0.03s)
- TestRepeatedStagedOutputIsCopiedAndListedOnlyOnce (0.02s)
- TestKeepEarlierRejectsDuplicateRosterWithoutDroppingIndependentDonor (0.00s)
- TestKeepEarlierDoesNotPromoteIncompleteDonorWorkspaces (0.00s)
- TestForegroundSuccessRequiresItsTerminalReceipt (2.02s)
- TestWaitSpendsOneBudgetAcrossMissingLabels (4.04s)
- TestWorkspaceTagKeyFollowsExactWhitespacePrefixedBuildScriptPath (0.02s)
- TestMissingSelectedBuildScriptBlobCannotEraseTagDependency (0.02s)
