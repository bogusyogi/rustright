# Actual consumer E2E regression extensions

These are additional executable test drivers. They are **not** stand-in gate implementations. Passing their own syntax checks, or supplying an `unbound` example, does not qualify the gate.

## RightKit #2382: required suites

`required_suites_journey.py` tests the exact real-generator/consumer seam that failed on 14 December. The positive case must produce a complete step list that includes both:

- `test:rust:desktop-app-template/qa-e2e:rightapp-qa-e2e`
- `test:rust:e2e-app:rke2e-engine`

Then it removes each required stage separately, requires the **real verifier** to refuse naming the missing ID, and substitutes a same-count unrelated stage to ensure stage count alone cannot pass. An unrelated failure is not a valid negative catch. The program writes its process logs and a terminal JSON report.

A reviewed binding is needed because this archive does not contain the production `rightkit` checkout or a verified generator/verifier command. Copy `required-suites.binding.example.json`, replace the placeholder argv **with the actual current public command**, and set `status` to `bound`. Do not create a fake generator to satisfy it.

```
python consumers/required_suites_journey.py \
  --repo /real/rightkit/checkout \
  --candidate-sha a8547f5adf51b4a3dfbe0a454de8d2a4935ad4e6 \
  --binding /reviewed/required-suites.binding.json \
  --out /new/required-suites-result
```

Exit `0` means all seven controls passed. Exit `1` means a failed assertion. Exit `2` means a required binding is missing: **BLOCKED**.

## All 53 behavior groups

`replay_all_groups.py` is a reusable genuine-process black-box E2E driver. `group-bindings.example.json` contains the SSOT's exact independently reviewed positive/negative requirements for every one of the 53 groups. Real fixture and gate command bindings are intentionally absent. The driver will not certify a case on command exit alone: it needs a valid positive product observation and the specific negative reason; it checks optional forbidden-work witnesses. It creates an isolated fixture per group, rather than recompiling the gate per row.

```
python consumers/replay_all_groups.py \
  --gate /verified/path/to/gate \
  --candidate-commit FULL_40_CHAR_SHA \
  --binding /reviewed/group-bindings.json \
  --out /new/group-replay-result
```

It records all 53 group outcomes and refuses a full pass while any applicable group is unbound. A group passing one scenario is not yet proof that every historical variant mapped to it has been exercised; the separate variant IDs and required platforms must still be verified. Documentary controls cannot be certified by a binary.

## What is already executable

The existing `suite/`, `controls/policy_journey.py`, `target/` and `transport/` are preserved, not replaced. They cover 160 narrowly scoped current checks, including actual Go QA, reuse, cancellation, standard checker and remote-route negative transport evidence. `controls/ssot_tripwires.py` adds 19 executable checks that the mapping and qualification verifier cannot silently lose cases. Those 19 do **not** count as RustRight engine or application tests.
