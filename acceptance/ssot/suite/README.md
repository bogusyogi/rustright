# Executable gate journeys

This suite invokes the **real supplied gate executable**. It does not replace the gate with a mock, import gate internals, or derive expected artifact bytes from the gate's planner. The fixtures are small Git repositories; Python workloads write independent process and product observations, and the Go lane runs actual `go test`. The native lane builds and executes a real Rust binary when Cargo is available.

Six independent journeys contain **50 assertion checkpoints**. State is reused within each journey. The candidate binary is supplied once, Go compilation caches are shared, and two independent journeys run concurrently by default. There is no recurring Cargo-versus-gate speed benchmark and no fresh repository per assertion.

## Run

Run from the pack root, using a freshly built candidate and the actual compiler executable:

```sh
python3 suite/run.py \
  --gate /absolute/path/to/gate \
  --candidate-commit FULL_SOURCE_COMMIT \
  --go /absolute/path/to/go \
  --out /absolute/path/to/new-result-directory \
  --parallel 2
```

On Windows use `python` and actual Windows paths. All process invocations use argument arrays; no command is executed with `shell=True`. The Python interpreter used to launch the suite becomes the fixture interpreter. Add `--native` only when the machine already has the required real Cargo, rustc and rustdoc. The suite never installs toolchains or dependencies.

The output directory must not exist. Existing results and shared caches are never deleted. `results.json` is the tracker import. It records the candidate executable hash, source revision supplied by the caller, suite digest, platform, every checkpoint, and links to its independent witness and exact process logs. A caller-supplied commit is explicitly distinguished from the measured binary hash; the release qualification must independently bind that binary to its source.

Exit status:

| Exit | Meaning |
| --- | --- |
| `0` | All selected implemented checkpoints passed. This still does not claim full ecosystem qualification. |
| `1` | At least one assertion failed. An intentionally rejected input is **not** a failing assertion when rejection was the expected behavior. |
| `2` | The run is incomplete because a required capability was unavailable, or invocation/setup was invalid. Missing Cargo is never a green skip. |

## What is executable here

| Journey | Observable checks |
| --- | --- |
| `entry_preflight` | Pinned floor order and tamper refusal; aggregate static errors; route separation; committed source and dirty-tree isolation; invalid source and route refusals. |
| `mixed_reuse` | Cold/warm reuse; exact package bytes; isolated producer invalidation; tamper and missing-output refusal; source-bound admission; duplicate, blank and unknown selectors. |
| `required_outcomes` | Actual output-free test execution; failed tests block otherwise intact outputs; first failing diagnostic; correction and job-status behavior. |
| `go_qa` | Actual Go test pass/fail/skip; Go QA under a real held OS compile-lane lock; red preflight prevents Go; hidden real Go compilation is rejected even if its wrapper swallows the error. |
| `recovery` | Ready/release barriers, end-to-end timeout, recovery, owned cancellation, descendant heartbeat termination, same-broker ownership, queued progression exactly once, busy-service liveness and idle/busy trim boundaries. |
| `native_reuse` | Real Cargo cold/warm/frontend-edit behavior; actual Rust executable output; Rust edit invalidation; deliberate formatted type error and refusal of stale output. |

## Evidence boundaries

The `RUN-*` IDs deliberately differ from the broad `G-*` catalogue contracts. A passed checkpoint proves its named behavior, on its recorded platform and candidate. It does **not** turn its entire historical SSOT group green.

The Python “native-selection-probe” tests producer selection only. It is not native compiler evidence. The native variant is separately identified and blocked without real tools. The Go lock variant holds the real OS lock reported by `gate paths`; it proves Go can proceed under that lock, but it does not impersonate an actual concurrent Rust compile.

The broker ownership variants use actual running and queued Node workload processes in one gate home. They prove that broker's queue/ownership behavior. They do not establish machine-wide Rust compiler exclusion across separate gate homes; that stronger native obligation remains open.

The standard fixture tests the gate's pinned-floor mechanism. It is not qualification of every rule in the distributed `gate-standard` binary. Likewise, current engine API tests do not prove that the RightKit launcher, generator and release admission have been absorbed into a single distributed entry. The tracker leaves those broader contracts open.

Actual Windows/macOS process behavior, cross-runner cache transfer, platform-native adapters, the packaged single entry, live hosted dispatch, and publication-provider handoff require their corresponding native or hosted qualification. They are not inferred from this local Linux process run.

## Regression deliberately left red

The required-Go-test skip case changes only a fixture input from `pass` to `skip`. It requires the actual Go test body to reach `t.Skip`, captures the `go test -json` output, then asks `gate stored` about the same commit. A gate that treats this required skipped case as successful must fail `RUN-H02-N-skipped-go`. Do not relax the test to make an exit-zero `go test` command sufficient proof.

## Runtime and cleanup

Phases share their warm fixture and execute in dependency order. Negative controls cannot be reported as passing unless their matching positive control passed. Tests are not filterable into arbitrary later phases. A journey setup failure leaves its unreached checkpoints blocked.

Services are started only for the cancellation journey. Cleanup first requests cancellation using the candidate's public job API, then stops only subprocess handles created by this fixture. It never kills a saved PID, sweeps by process name, cleans the machine's Cargo target, or modifies a production installation.

The retained fixture files are diagnostic evidence. For a portable evidence archive, copy every relative path listed by a result alongside `results.json`; service/cache binaries are not needed to view those results. Preserve the full failed fixture separately when reproducing a defect.
