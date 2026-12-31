# Replaying December Gate failures

Run from a clean regression branch on the Mac with published Gate, Legion, Git, Python 3 & the qualification toolchains. The register remains frozen at 18 cases. Historical tests live here as text so Go never builds them as a separate package.

```sh
register=qualification-gate/src/e2e/testdata/dec30/register.json
legion regression check --register "$register"
legion regression replay --register "$register" --current HEAD
legion regression report --register "$register" --current HEAD --target 100 --out .legion/regression/coverage.md
```

Use `--case D08` for a single replay. Run one replay per results directory. Each check must fail for its registered reason on the broken revision & pass on both repaired and current revisions.

D01–02 check qualification fixtures. For D03–18 Legion overlays the named witness, result helper & runner. The runner copies the revision's Gate module unchanged into a disposable primary test project under `/Volumes/D/claude`, adds one test & its result writer, then uses the installed Gate for a focused qualification. No release binary is installed. The temporary project has its own local Git origin. Build receipts identify the temporary commit. Legion binds the inputs to the original SHA. Results come from explicit assertions, with matching Gate exit status required. Compilation errors, skips, missing markers & failed controls earn no credit.

D08 counts Git blob readers for unrelated history. D17 checks launch ordering deterministically & probes the child priority on macOS. D18 serves controlled registry responses inside the test process. These checks measure specific causes. They do not qualify a release or replace the full Mac & Windows suites.
