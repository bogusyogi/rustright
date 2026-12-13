# Direct Go QA must retain the caller's caches

## Finding

At the inspected candidate `88407aabfd35e36a0c3b1d59622ce12b910d6e04`, direct Go QA says it uses the user's Go caches, but constructs its environment through `stepEnv`. The shared `ownEnv` list includes `GOCACHE` and `GOMODCACHE`, and `stepEnv` removes every listed variable, even when the configuration explicitly declares it. Direct Go QA then restores toolchain and offline controls but does not restore these two cache locations.

Sources: [run.go](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/src/run.go#L23-L47), [goqa.go](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/src/goqa.go#L65-L88).

For an ordinary unchanged user home, Go may still find its default cache. For an isolated test home, those defaults point into that fixture's private home/cache directories. Consequently separate fixtures can rebuild the same Go dependencies despite the runner supplying shared cache paths. The defect is the loss of explicitly selected cache locations; this report does not assign the historical suite's entire runtime to this one cause.

## Included correction

[`patches/goqa-preserve-caches.patch`](patches/goqa-preserve-caches.patch) restores nonempty caller `GOCACHE` and `GOMODCACHE` values in the direct `goQA` path only, after `stepEnv`. Empty or missing values retain Go's defaults. Invalid paths remain Go errors rather than being silently corrected.

The patch leaves the shared environment filter in place for ordinary controlled build steps. Direct Go QA continues to select the installed toolchain, use read-only module resolution, disable automatic workspace discovery, and disable module-network access. No gate scheduling change is included.

This is the only production-source modification used for the included passing process evidence. That evidence is for **the recorded candidate plus this patch**, not the pristine candidate. The application-fixture embedded-input patch is separate and was not applied during the process run.

## Regression assertion

`TestGoQAIndependentAfterClassA` runs an actual `go test` workload while another workspace holds the real gate's compile lane. The Go test writes an independent witness containing its compile lease, input mode, commit, and the result of `go env -json GOCACHE GOMODCACHE`.

The enclosing E2E journey requires:

1. Class A failure starts no Go workload.
2. Go QA completes while the other build is still held, queues no Go compile job, and receives no gate compile lease.
3. Both effective cache paths equal the runner's explicitly supplied shared paths.
4. Actual Go assertion failure remains a failure with a readable log.
5. An expired request reports timeout and starts no later dispatch.

Compilation caches are shared; test results are not reused to skip these assertions. The generated workload uses `go test -count=1 .` and contains no external module dependencies or recursive invocation of RustRight's own suite.

The original candidate's environment filter was inspected directly. The final suite was executed against the patched candidate; a separate full unpatched control run was not performed. See the recorded validation evidence for the exact scope and host.
