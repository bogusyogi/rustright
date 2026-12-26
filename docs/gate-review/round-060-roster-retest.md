# Linux roster regression retest

Published Gate 0.6.39, local Linux, workspace qualification-gate-src, commit `05dd49794c16529480d5ba062cc344b2eec87cf1`, tree `00687e34124e101fd4dd0137c13325abbcc06610`.

Compared with `0fbea535fba1438b62a409a06190180e68ebea5a`, both roster tests switched from FAIL to explicit PASS. No new failing labels; 21 remain. Gate Go package exited FAIL after 89.241 s. This is not an overall Gate verdict or an E2E pass. Hosted CI was not started.

- TestKeepEarlierDoesNotPromoteIncompleteDonorWorkspaces (0.00s)
- TestKeepEarlierRejectsDuplicateRosterWithoutDroppingIndependentDonor (0.00s)

## Residual package failures

- TestCargoFetchRequiresTheSelectedRegularPinBytes (0.13s)
- TestFetchDeadlineBoundsCommittedPlanBlobRead (14.15s)
- TestForegroundJSONDoesNotClaimPassAfterFinalReceiptFault (1.01s)
- TestGateToolsOmitEquivalentNativeShimPaths (0.00s)
- TestGitImmutableMemoDoesNotPinAHexPrefixBranch (0.03s)
- TestGitImmutableMemoAcceptsOnlySingleExactObjectSelectors (0.00s)
- TestGoReadinessKeepsARelativeMachinePATHSelectionAcrossTheWorkspaceCWD (0.03s)
- TestPnpmFetchStagesOnlyTheSelectedCommittedLocalSettingIncludes (0.03s)
- TestCargoRetainedOutputProofRequiresUnchangedBytes (0.00s)
- TestExplicitRustcCannotBorrowLegacyRetainedCompilerProof (0.05s)
- TestRetainedTestsProbeCargoCompilerOverride (0.01s)
- TestRustFingerprintBindsSelectedBinaryBehindUnchangedRustupProxy (0.01s)
- TestRustNestedCompletionCannotQualifySeparateAbortedProgram (0.00s)
- TestToolchainPinRejectsSelectedSymlinkInsteadOfStagingItsTargetName (0.03s)
- TestScopeOnlyTheTimeCapStopsAStep (0.00s)
- TestExpiredStageDoesNotStartAnotherCopyOrManifest (0.03s)
- TestRepeatedStagedOutputIsCopiedAndListedOnlyOnce (0.01s)
- TestForegroundSuccessRequiresItsTerminalReceipt (2.02s)
- TestWaitSpendsOneBudgetAcrossMissingLabels (4.03s)
- TestWorkspaceTagKeyFollowsExactWhitespacePrefixedBuildScriptPath (0.02s)
- TestMissingSelectedBuildScriptBlobCannotEraseTagDependency (0.02s)
