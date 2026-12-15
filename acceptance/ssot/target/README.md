# Target acceptance: the work moving out of RightKit

This directory contains **three executable black-box journey functions with 54 positive/negative checkpoints**. They cover the consolidated gate's typed plan, workflow generator and release admission. These assertions are deliberately separate from the existing gate's working command surface. The proposed architecture specifies those responsibilities but does not yet fix their command-line grammar or complete JSON schema.

**Current delivery scope is Cargo, Go and Node for the 14 named Right Suite repositories:** HeardRight, CodeRight, Pulse, GenRight, PostRight, MailRight, ViewRight, CutRight, ScrapeRight, RightPass, PlayRight, Ember, SwiftRight and Legion. Swift, Gradle, CMake, Python and custom adapters are deferred; they add no required discovery checkpoints, native roots or blocking prerequisites to this delivery. A product's inclusion does not imply that every one of its deferred platform adapters must qualify now.

**An unbound operation is BLOCKED, not passed.** The supplied binding file is a template, and the runner refuses to treat it as a production binding. Missing capabilities remain visible in the tracker. Implementing an assertion is different from implementing the feature it tests.

## Run

```sh
python target/run_target.py --gate /absolute/path/to/candidate-gate --out evidence/target-unbound
```

That command measures the real candidate's SHA-256 and records the target checkpoints as blocked because no actual target-operation binding was supplied. It exits nonzero.

Once the corresponding public operations exist, bind them explicitly:

```sh
python -m pip install -r target/requirements.txt
python target/run_target.py \
  --gate /absolute/path/to/candidate-gate \
  --engine-sha REAL_40_CHARACTER_COMMIT \
  --binding /absolute/path/to/reviewed-binding.json \
  --out evidence/target-candidate
```

Use a new output directory for each run. No existing evidence is overwritten. No commands are sent through a shell. The timeout defaults to 60 seconds per command and is capped at 300 seconds. This runner starts no hosted dispatch and performs no real upload. A release driver must honor `send: false` and the `GATE_ACCEPTANCE_NO_SEND=1` environment.

The Python standard library handles plan and admission tests. Workflow inspection additionally needs PyYAML so that the test checks **actual generated YAML bytes**, rather than trusting a second generator-reported model. The loader deliberately treats GitHub's `on` key literally instead of YAML 1.1's Boolean interpretation.

## Three journeys

| Journey function | Positive/negative pairs | What is observed |
|---|---:|---|
| `journey_plan` | 13 | Three native adapter/root discoveries, plus cycle, missing prerequisite, output collision, deploy effect, missing output-free outcome, missing input, escaping output, wrong source, app-chosen target and missing standard |
| `journey_workflow` | 6 | Actual deterministic files, exact engine pin, dispatch-only trigger, agreed permissions, source/request binding and retained app outcomes; one mutation per refusal |
| `journey_release` | 8 | Real packaging-before-installed-QA-before-publication control, then failed/missing/cancelled/pending/skipped output-free QA, equal-count identity substitution, same-size tamper and unsupported provider |

The plan journey reuses one committed mixed-language fixture and one accepted plan. Workflow phases reuse that accepted plan and two generated files. Release phases reuse the valid product/package chain and alter one outcome or artifact at a time. A prerequisite failure prevents dependent phases from claiming an intended negative result.

**Scope:** Plan discovery is not native compilation. A statically discovered Go root does not prove Go execution, and a dry-run Node package does not prove a DMG, Windows installer, mobile package or real provider upload. Applicable native/hosted controls stay unqualified until exercised. Deferred adapter controls remain deferred and do not block the current Cargo/Go/Node delivery.

## Binding contract

`contract-binding.example.json` documents placeholder argv. **The example flags are illustrative.** They are not asserted to exist in current RustRight, and the test runner does not silently implement them. A reviewed binding maps the real public entry or a transparent command/JSON adapter to these operations:

| Operation | Required behavior | Additional placeholders |
|---|---|---|
| `prepare_fixture` (optional) | Translate only the minimal declaration's syntax for the real native-discovery contract; no fabricated results, no weakening/removing required products | none |
| `discover` | Invoke the actual gate's static discovery on the selected committed tree | none |
| `validate_plan` | Invoke the actual gate's validation of the supplied plan against that source | `{plan}` |
| `generate_workflow` | Invoke the actual generator and write its real caller workflow | `{plan}`, `{workflow}` |
| `verify_workflow` | Invoke the gate's verification of that actual workflow against the plan | `{plan}`, `{workflow}` |
| `release_scenario` | Execute authentic gate production/admission and the real downstream dry-run consumer for a scenario | `{scenario}` |

Common placeholders are `{gate}`, `{repo}`, `{commit}`, `{tree}`, `{fixture}`, `{engine_sha}`, `{out}` and `{python}`. Values substitute inside individual argv elements and never undergo shell interpolation. A binding can use JSON pointers `response_paths.plan` and `response_paths.release` to locate the returned data. `error_codes` can map the test's semantic error names to the actual gate's stable codes. It cannot map an unrelated prerequisite error to the expected refusal.

Changing `status` from `template-not-bound` to `bound` says the mapping has been connected to those actual operations. It does **not** grant permission, establish a runtime pass, or bypass normal gate admission. The binding bytes are hashed into the result. If an adapter normalizes JSON names, its source and test evidence must be reviewed alongside the gate; it must never manufacture success, infer absent results, create a second planner, or recompute the expected answer.

## Independent fixture and plan shape

The runner creates a local Git repository with **real native manifest/source files for Cargo, Go and Node only**, plus Node scripts for the release fixture. The fixed `fixture-contract.json` independently names the expected roots, product IDs, required test IDs and release order. The small `.gate.toml` uses a documented **test-fixture grammar** (`rustright.target-fixture/1`), not a secretly assumed production grammar. If production uses different minimal declaration syntax, `prepare_fixture` can translate it before the source is committed and selected. It must preserve the fixture's independently asserted graph and actual manifests. The Python test runner itself is harness infrastructure; it does not request a Python product adapter.

The normalized typed plan inspected by the tests has this shape:

```json
{
  "source": {"commit": "selected Git commit", "tree": "selected Git tree"},
  "standard": {"identity": "actual pinned standard identity"},
  "nodes": [
    {
      "id": "product-cargo",
      "adapter": "cargo",
      "root": "rust",
      "prerequisites": [],
      "input_closure": ["rust/Cargo.toml", "rust/Cargo.lock", "rust/src/main.rs"],
      "expected_outputs": ["out/cargo/product"],
      "required_outcomes": ["test-cargo"],
      "effect_class": "build",
      "env": {}
    },
    {
      "id": "test-cargo",
      "adapter": "cargo",
      "root": "rust",
      "prerequisites": ["product-cargo"],
      "expected_outputs": [],
      "effect_class": "test"
    }
  ]
}
```

The same product/test naming applies to the three current adapters. The runner checks exact root ownership and producer→test edges, retains output-free tests, and rejects duplicate IDs. Additional legitimate discovered nodes are allowed. This does not merge native roots or demand a Cargo root in a non-Rust product.

A successful operation exits zero with JSON. A negative validation exits nonzero with `errors: [{"code": "specific semantic cause"}]` and no `work_started: true`. The named fault is accepted only after its equivalent valid control was accepted. A compiler, path or permission failure that prevents the intended assertion is not a passing negative control.

## Actual workflow file contract

The generated caller uses only `workflow_dispatch`, `permissions: {contents: read}` and one canonical call to `bogusyogi/rustright/.github/workflows/gate-reusable.yml@<selected 40-character SHA>`. Its `with` inputs include nonempty `expected_sha`, `expected_tree`, `request_id` and the declared `required_outcomes` set. If the real reusable-workflow input grammar differs, a transparent binding must preserve these semantics; the test does not permit dropping app outcomes while mapping names.

The tests compare two generated files byte for byte, parse the actual YAML, then mutate one field and call the actual verification operation. JSON is used to encode the mutated workflow because JSON is a YAML subset. Native hosted run/attempt binding and live dispatch are **not** established by these source/workflow tests.

## Release scenario driver contract

The architecture's release API is not concretely specified yet. Therefore this pack supplies the **executable oracle and scenario contract**, not a fake gate that accepts invented stored replies. `release_scenario` must be bound to a driver that invokes the actual gate entry and actual downstream dry-run consumer. The driver executes the tiny real fixture commands under owned state, then returns their original evidence. The runner hashes actual artifact bytes and retained gate command logs.

The scenario JSON declares `schema: rustright.release-acceptance-scenario/1`, the exact selected source, `send: false`, required outcome IDs and known expected product/package bytes. The valid scenario performs:

1. Actual producer writes `gate-acceptance-product-v1\n`.
2. Actual required producer test runs and returns its named observation with no file output.
3. Gate admits those producer outputs for packaging.
4. The downstream package step writes `PACKAGE\n` followed by the producer bytes, with no compiler.
5. Actual output-free installed-package test checks those exact bytes.
6. Gate admits the complete final outcome set and exact final bytes for publication; sending remains disabled.

The negative scenarios alter just the named outcome state or artifact. **The driver may not fabricate a positive outcome or tamper with a signed success record and then count an unrelated signature error as the required failed-test refusal.** Failed/cancelled/pending/skipped outcomes must arise through the real execution or supported deterministic fault-injection boundary. A missing/identity-swap case may alter an evidence set presented to admission, but the specific missing-required-outcome assertion must be reached. If the interface cannot reach that witness, the case remains blocked.

The driver's normalized `release` result includes:

```json
{
  "evidence_origin": "actual-gate",
  "gate_binary_sha256": "measured candidate digest",
  "source": {"commit": "selected source"},
  "upload_attempts": 0,
  "compiler_starts_during_admission": 0,
  "gate_command_logs": [
    {"path": "absolute owned run log", "sha256": "actual log digest"}
  ],
  "product": {"path": "absolute owned product", "sha256": "actual product digest"},
  "package": {"path": "absolute owned package", "sha256": "actual current package digest"},
  "events": [
    {"name": "producer"}, {"name": "producer-test"},
    {"name": "packaging-admission"}, {"name": "package"},
    {"name": "installed-qa"}, {"name": "publication-admission"}
  ],
  "outcomes": [
    {"id": "producer-test", "status": "passed", "outputs": []},
    {"id": "installed-qa", "status": "passed", "outputs": []}
  ],
  "packaging_admission": {"accepted": true, "exit_code": 0},
  "publication_admission": {"accepted": true, "exit_code": 0, "errors": []}
}
```

Each command log has the real `argv`, `exit_code`, `stdout` and `stderr`. Artifact/log files must live under the owned run directory; their independent digests must match. The stage list proves ordering only when its recording is bound to those actual commands—review of the driver is part of the binding. Self-reported counters alone are not an independent native compiler witness. This target suite therefore never claims complete native qualification even if every configured assertion passes.

## Evidence output

`results.json` uses `rustright.acceptance-results/1`, measures the candidate executable, source/test-suite digest, binding digest and actual host, and lists each checkpoint separately. `full_qualification` is always false: these three journeys cover only this stated contract scope. The main pack merges these case definitions into the SSOT catalogue; a passing narrow assertion never turns an entire behavior group green.

No reference implementation or fake passing gate is bundled. The test code can be syntax-checked and its missing-binding behavior verified here; real feature results are produced only once the candidate exposes and runs the corresponding operations.
