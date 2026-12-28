# Linux staging-dedup retest

Local published Gate 0.6.39 workspace qualification-gate-src, commit `255f2cf95c4538b8b4f8e713199313a418b0e9c2`, tree `d2eceff7a15cc4196d064f0a12bc5f2122508139`.

Repeated staged outputs switched from FAIL to PASS; distinct staged outputs still pass in declaration order. The Gate package ended FAIL at 89.897 s: 20 failing labels, none new versus the roster retest. E2E process still running at this checkpoint; no terminal Gate verdict. No hosted CI.

- TestDistinctStagedOutputsKeepDeclarationOrder (0.01s)
- TestRepeatedStagedOutputIsCopiedAndListedOnlyOnce (0.02s)

## Residual package failures

- TestCargoFetchRequiresTheSelectedRegularPinBytes (0.14s)
- TestFetchDeadlineBoundsCommittedPlanBlobRead (14.15s)
- TestForegroundJSONDoesNotClaimPassAfterFinalReceiptFault (1.01s)
- TestGateToolsOmitEquivalentNativeShimPaths (0.00s)
- TestGitImmutableMemoDoesNotPinAHexPrefixBranch (0.03s)
- TestGitImmutableMemoAcceptsOnlySingleExactObjectSelectors (0.00s)
- TestGoReadinessKeepsARelativeMachinePATHSelectionAcrossTheWorkspaceCWD (0.01s)
- TestPnpmFetchStagesOnlyTheSelectedCommittedLocalSettingIncludes (0.04s)
- TestCargoRetainedOutputProofRequiresUnchangedBytes (0.00s)
- TestExplicitRustcCannotBorrowLegacyRetainedCompilerProof (0.05s)
- TestRetainedTestsProbeCargoCompilerOverride (0.01s)
- TestRustFingerprintBindsSelectedBinaryBehindUnchangedRustupProxy (0.01s)
- TestRustNestedCompletionCannotQualifySeparateAbortedProgram (0.00s)
- TestToolchainPinRejectsSelectedSymlinkInsteadOfStagingItsTargetName (0.03s)
- TestScopeOnlyTheTimeCapStopsAStep (0.00s)
- TestExpiredStageDoesNotStartAnotherCopyOrManifest (0.03s)
- TestForegroundSuccessRequiresItsTerminalReceipt (2.02s)
- TestWaitSpendsOneBudgetAcrossMissingLabels (4.04s)
- TestWorkspaceTagKeyFollowsExactWhitespacePrefixedBuildScriptPath (0.03s)
- TestMissingSelectedBuildScriptBlobCannotEraseTagDependency (0.02s)
