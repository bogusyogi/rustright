# Run the SSOT acceptance suite

Use a clean Git checkout. The [offline tracker](../SSOT-Failure-to-E2E-Tracker.html) and [control register](Control-Status.csv) relate each original ID to the code and evidence that decide it. A negative control passes only when the intended defect is observed or refused for the expected reason. A setup failure, skipped test or missing witness cannot substitute for that observation.

## Check the inventory

Run these commands from `acceptance/ssot` with Python 3.12 and PyYAML 6.0.3. Keep the outputs outside the source checkout. Set `OUT` to a fresh absolute directory and `ARCHIVE` to a RustRight Archive checkout that contains both historical objects.

```bash
mkdir -p "$OUT"
python3 tools/audit_archive.py "$ARCHIVE"
python3 tools/verify_pack.py --json
python3 -m unittest discover -s ../../.github/scripts
python3 -m unittest discover -s controls
python3 controls/ssot_tripwires.py --out "$OUT/tripwires.json"
```

The audit reads the original `SSOT.md` at `e7e87f35dd75f991b495caa1420407f3c96ee189` and the annex at `e305605fa8f4ddea050c3a5edf605187e13e426a`. It checks the supplied source files, the historical excerpts and the episode inventory. These checks protect traceability. They supply no gate or application passes.

## Prepare the Linux candidate

Use Git, GitHub CLI, Go 1.27.5, Rustup with Rust 1.100.1, rustfmt and clippy, GCC, CMake, pkg-config, zlib development files, Node 26.15.0 and pnpm 12.29.0. Keep at least 5 GiB free throughout compilation. Use a disposable Linux environment with its own build cache. Set `BASE` to a clean RightKit checkout at `4f7e94094bfd611db3eb1636553700514a377f4c` and `PREVIOUS` to a RustRight checkout at `1d8f442e9db05cf57bf74524bd79d9217efefbaa`.

```bash
export PYTHONDONTWRITEBYTECODE=1
sha=$(git rev-parse HEAD)
tree=$(git rev-parse 'HEAD^{tree}')
(
  cd ../../qualification-gate/src
  go build -trimpath -buildvcs=false -ldflags "-X main.commit=$sha" -o "$OUT/gate" .
  go build -trimpath -buildvcs=false -ldflags "-X main.commit=$sha" -o "$OUT/gate-standard" ./standard
)
python3 consumers/prepare_pair.py "$BASE" "$OUT/pair" > "$OUT/pair.json"
(
  cd "$OUT/pair"
  pnpm install --frozen-lockfile --ignore-scripts --ignore-pnpmfile \
    --filter rightkit-shared --filter @rightkit/release... --filter @rightkit/ci... --filter @rightkit/onboarding... --filter @rightkit/lint...
)
pair=$(git -C "$OUT/pair" rev-parse HEAD)
python3 consumers/prepare_fixture.py "$OUT/pair" "$OUT/fixture" > "$OUT/fixture.json"
```

The merged RightKit base already includes the [historical companion changes](consumers/companion/). The pairing tool binds all six engine pins to `sha`. It leaves `BASE` untouched. The fixture generator checks every Git blob in the canonical CI-only child. Both tools work locally. A new engine commit requires a new pair and fixture, even if only the acceptance code changed.

## Exercise the Linux loop

The supported hosted path uses the exact engine commit, an isolated RightKit candidate ref containing `pair` and the canonical new fixture ref and commit from `fixture.json`. The fixture must be on the repository named in that file. Keep both refs fixed throughout the run. With those refs available, dispatch `r22-qualification-proof.yml` on the candidate with `admission_commit=$pair`, `ci_only_fixture` set to the fixture commit and **`linux_acceptance=true`**. The stored archive pair is consumed by the Linux launcher. It makes two bound requests and must reuse one dispatched child with three separate Ubuntu cache jobs.

After that run succeeds, dispatch [Consolidated Gate qualification](../../.github/workflows/consolidated-gate-qualification.yml) on the exact RustRight branch. Pass `expected_sha=$sha`, `expected_tree=$tree`, a unique `request_id`, **`linux_loop=true`**, `rightkit_run` and `rightkit_attempt`. Without the Linux flags, the workflows select the release path. The Linux path runs all three E2E partitions, all twelve lab seeds, six mutation partitions and the coordinator. Each Linux E2E partition requires a terminal pass for every scheduled top-level Go test and rejects skips. The workflow retains the Go event streams with the partition number. The final job requires all of them and rechecks the exported evidence. No publish step is part of this loop.

For a local replay, set `RUN` and `ATTEMPT` to that successful RightKit run and attempt. Use authenticated `gh` read access. CI may provide `SSOT_REPORT_TOKEN` to the coordinator for cross-repository artifact reads. Only its hosted evidence reader receives that credential.

```bash
python3 tools/run_acceptance.py --candidate-commit "$sha" \
  --gate "$OUT/gate" --standard "$OUT/gate-standard" --go "$(go env GOROOT)/bin/go" \
  --native --previous-source "$PREVIOUS" --rightkit "$OUT/pair" --rightkit-commit "$pair" \
  --linux-loop --hosted-run "$RUN" --hosted-attempt "$ATTEMPT" --out "$OUT/coordinated"
```

If the GitHub API works but redirected downloads fail, supply `--hosted-artifact-dir DIR` as well. Put the untouched parent package, native and child ZIPs in that folder as `<artifact-name>.zip`. The directory replaces only the transfer of ZIP bytes. The verifier still reads the live run and artifact inventory, rejects expired entries and compares the length and SHA-256 of each original download before extracting it.

To diagnose offline, omit the two hosted identifiers. Missing hosted proof blocks six direct controls and their six dependants. The coordinator exits 0 on a host pass, 1 on failure and 2 for incomplete evidence or an invalid suite. It preserves failed commands and records the reason for each unresolved case. Independent rebuilds must match both binaries. The hosted verifier checks GitHub metadata, original artifact digests, native receipts, actual child jobs and deliberate mutations of those observations.

## Check and inspect results

```bash
python3 tools/export_evidence.py "$OUT/coordinated" "$OUT/ssot-evidence.zip"
python3 tools/verify_pack.py --json --qualify --check-evidence \
  --platform linux/x86_64 --candidate-commit "$sha" --results "$OUT/ssot-evidence.zip"
python3 tools/render.py --results "$OUT/coordinated/results.json" --out "$OUT/tracker"
```

Require `requested_platforms_passed=true` for the Linux evidence. The complete workflow must also succeed. The tracker displays reported outcomes and source links. Only the verifier reads the referenced evidence bytes. An exported ZIP contains the report, subordinate reports, original witnesses and their hashes. Never combine green rows across runs.

Release qualification has a separate decision. It needs the release profile, the same pair, independent Linux, Windows and macOS reports, interactive witnesses and installed-product proof where required. Use `--qualify --check-evidence` without a platform override and supply each report with `--results`. The Linux profile is rejected by that join. The optional `--disposable-product` path permits actual installation only on an explicitly selected disposable product host.

## Which tests establish a Linux pass

The standalone workflow executes all Go E2E names and all testkit lanes. The coordinator binds selected Go tests again to the exact candidate and records the corresponding SSOT assertions. Three such tests exercise compiler admission, shared Cargo identities and an unrelated build while another repository runs a held test. The Linux history runner also records kernel lock ownership, build-script ancestry, product execution and a refused Rust library build. Inspect the `HIST-native-lease` and `HIST-native-held` evidence in the exported report. This requires the ordinary Linux process filesystem and inotify.

The repository's own `gate ci --to compile` is a separate compatibility check. Its Go QA cannot issue raw compiler commands. The `gate_managed` build tag keeps the two tests that deliberately compile with raw Cargo in the standalone suite, where both are required by name. The managed testkit selects the nine process journeys. Standalone qualification selects all ten, including `TestNativeCargo`. A managed pass cannot replace the standalone jobs or the paired application evidence.

## Maintain the mapping

[Bindings](catalogue/bindings.py) name the exact assertions for each previously unbound automated control, including extra requirements on specific hosts. The verifier checks that all required direct assertions can run on each declared host. Each derived result carries its underlying witness paths. The seven #2382 checks and all 36 initial RK entries have direct bindings. The [consumer runbook](consumers/README.md) and [target contract](target/README.md) describe their inputs.

After reviewing a source change, run `python3 tools/refresh_catalogue.py`, inspect the resulting inventory, run `python3 tools/verify_pack.py --seal --json`, and regenerate the checked-in views with `python3 tools/render.py`. Repeat the integrity checks and run the candidate from a clean commit. An earlier report remains valid only for its original source and suite digest.
