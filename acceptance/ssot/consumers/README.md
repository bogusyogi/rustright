# RightKit consumer regressions

The coordinator runs `run_consumers.py` against the supplied clean RightKit checkout. It compares the full commit before invoking the release CLI. The original application fixture is a committed Cargo and Tauri project. Tests call `right-release sync` and `sync --check`, remove one test or setup output, commit a missing lock, and compare the repaired declaration byte for byte.

## RightKit #2382 required suites

The checked-in `required-suites.binding.json` uses the production `packages/release/cli/right-release.mjs steps --qualification-plan` and its `--verify` option. Use [prepare_pair.py](prepare_pair.py) at a clean engine commit as described in the [runbook](../README.md). The original `a8547f5adf51b4a3dfbe0a454de8d2a4935ad4e6` reports both missing stages and exits 2 at generation. This is a failed generator check with five dependent checks blocked. Applying the correction changes the candidate identity. Record the new full SHA for every run.

The seven SEAM checks require one compile-only Cargo row and a separate installed-QA binding for each of these identities.

- `test:rust:desktop-app-template/qa-e2e:rightapp-qa-e2e`
- `test:rust:e2e-app:rke2e-engine`

On any supported host, the driver verifies the committed manifest hashes and the release-critical journeys declared for Windows and macOS. It requires a positive verifier response bound to the exact plan bytes, then removes one stage at a time and makes a same-count substitution. Each negative must exit 2 and name exactly the omitted suite. The standalone driver and coordinated runner call the same implementation.

Run from `acceptance/ssot` with `RIGHTKIT` set to the clean checkout and `OUT` to a new directory outside it. Install the dependencies in [DEPENDENCIES.md](DEPENDENCIES.md) first.

```sh
python3 consumers/required_suites_journey.py \
  --repo "$RIGHTKIT" --candidate-sha "$(git -C "$RIGHTKIT" rev-parse HEAD)" \
  --out "$OUT"
```

The driver exits 0 after all seven controls pass, 1 for a failed assertion and 2 for a blocked run. It retains process logs, plan bytes, the three mutated inputs and `results.json`. Planning verifies declarations only. Gate execution, the trusted documentation check, installation of sealed bytes and native QA each require their own evidence.

## Publish preflight

The coordinated seam run adds `RK-PUBLISH-ROUTE-P`. It requires the companion changes to the root-plan checks and the R22 workflow pin assertions. On Linux, install Node 26.15.0, pnpm 12.29.0 and Rustup with the toolchain from RightKit's `rust-toolchain.toml`. Install the locked dependencies in that checkout, including the TypeScript dependency needed by the live file-read check.

```sh
(
  cd "$RIGHTKIT" &&
  pnpm install --frozen-lockfile --ignore-scripts --ignore-pnpmfile \
    --filter rightkit-shared --filter @rightkit/release... --filter @rightkit/ci... --filter @rightkit/onboarding...
)
python3 consumers/run_consumers.py --only seam --native \
  --gate "$GATE" --standard "$STANDARD" --candidate-commit "$(git rev-parse HEAD)" \
  --rightkit "$RIGHTKIT" --rightkit-commit "$(git -C "$RIGHTKIT" rev-parse HEAD)" \
  --out "$OUT"
```

Use a fresh `OUT` and the gate and standard built for this RustRight commit. The Linux command runs the production `node scripts/ci/publish-preflight.mjs` entry, which checks workflow contracts, prepares Rust and runs three Node test suites. It performs no publication. A Linux child subreaper collects orphaned test processes in containers whose PID 1 leaves zombies behind. It preserves the lock tests and their process-group checks.

Windows and macOS run the six affected release tests directly. Every host must report this RightKit commit and tree, both installed-QA stage IDs and a standalone refusal. Missing assertions, skips, cancellations and failed tests invalidate the result. Neither this control nor the standalone seven supply evidence of installed application QA.

## Group coverage and release admission

The coordinator executes all registered RK checks through [run_consumers.py](run_consumers.py). [The group bindings](../catalogue/bindings.py) combine their observations with specific runtime, history, Go, target, hosted and upstream checks. Each negative derived control requires its positive baseline. The historical example in `group-bindings.example.json` belongs to a standalone diagnostic driver. It contributes no results to the coordinator.

The [paired changes](companion/) require a successful installed-QA record bound to the required product and package. Missing, stale, mismatched or unsuccessful required evidence blocks publication. Linux exercises the release policy, stored admissions and disposable test packages. Native installed-product cases require their own host, exact source and installer evidence. The Linux hosted profile skips the release join and uses a candidate-specific concurrency group.
