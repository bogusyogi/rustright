# Approved dependency feature policy and dependency-only cache warmup

Status: candidate for Validate review and implementation. This is a contract and
registry-only review projection, not a claim that the installed Gate performs these operations.

The owner-supplied `FEATURE-UNIFICATION.toml` is the single authoritative
versioned policy. It is provided through the private deployment workspace because
the full inventory includes nonpublic repository and manifest paths. The
`REGISTRY-UNIONS.review.toml` projection is only a review aid; Gate must never
treat it as an independent source or broaden the full policy from it.

## Admission

- Resolve the actual dependency identity (package, version, source and checksum),
  including package aliases, workspace inheritance, path/patch ownership and target
  and dependency kind. Respect default/optional settings. Never classify a path
  source as a registry dependency by name alone.
- The approved canonical requested feature names are policy, not all available
  names and not the feature implication closure. Where a reviewed compatible cohort
  permits normalization, align a subset using the existing deterministic repair
  workflow, before queue entry. Do not promote unreviewed unions.
- Reject any declaration outside the approved requested set, with package, source,
  version, consumer manifest, target/kind, offending names, expected set and policy
  revision. Reject unproven source/scope, missing required policy or unresolved
  identity; do not guess or silently add an exception. Held existing declarations
  retain only their explicitly listed exact baseline. New requested names require
  reviewed policy change and qualifying the new revision. Default-feature and
  optional changes cannot be disguised as feature-name alignment.
- The same policy applies during development and CI. Use existing CI repair commit
  authority only for explicitly deterministic repairs; qualify the new SHA.
  Explicit commit and production release inputs are immutable. No external
  freshness upgrade is triggered by this policy.

## Local dependency-only warmup

Gate owns a dependency-only cache-warming route. It accepts the approved policy
revision, enumerates approved exact dependency compilation identities, computes
the actual resolved feature closure and host/target/profile/toolchain/flags and
build-script inputs, and uses its existing local shared target/cache and queue.
Run on the owner Mac and Dell independently, with native target distinctions.
Do not build full consumer apps, test customer journeys, install, sign, publish,
or release products merely to populate the dependency cache.

Warm exact applicable compile units, deduplicate identical ones, preserve
incompatible or held variants, and use the compiler's actual fingerprint instead
of declaring reuse based on counts. Match the normal app development settings
rather than inventing a substitute build profile or a different cache. The
command must report the exact policy revision, crate/source/version/checksum,
effective features, target, host, profile, flags, toolchain, cache key, elapsed
compile or reuse time, result, and reason for skipped/failed units. Emit normal
Membrane telemetry. An identical repeat should demonstrate reuse by actual Gate
receipts; subsequent normal app builds remain the end-to-end test. Keep raw Cargo
blocked outside Gate.

## Required verification before merge/activation

1. Positive: allowed exact union accepted, compatible subset normalized with
   a recorded repair, workspace-inherited and alias declarations matched, legitimate
   source-owned path packages distinct from published registry packages.
2. Negative: unknown feature, wrong source/version, wrong target/kind/default,
   unresolved lock and held variant outside its approved consumer scope rejected
   with exact diagnostics. A user's new feature request cannot auto-expand policy.
3. Warmup: Mac and Dell native dependency-only receipts on exact policy, with
   deliberate profile/feature mismatch not falsely counted as a hit, and unchanged
   repeat proving reuse. No app binaries, installs, or release artifacts.
4. Full owner inventory is reviewed separately in the private workspace; integrate
   the exact reviewed policy hash. Do not activate rejection against a draft or
   incomplete policy.

## Version convergence and drift telemetry

The same approved policy owns the resolved version, source and checksum for each
dependency cohort. An external registry publication alone is a freshness warning,
not approval to upgrade. Record available version and policy version in Membrane
without changing the lock. An app attempting to resolve an unapproved version is
version drift: report the package/source, approved and observed versions,
consumer/workspace, lock path and revision, machine, target/profile, policy
revision and reason in telemetry before admission. Repair eligible deterministic
lock/declaration drift back to the approved version through Gate's existing
repair route; otherwise reject with the exact conflict and required policy
decision. Explicit SHA/release inputs remain immutable; eligible CI repairs create
and qualify a new commit.

An approved compatible dependency upgrade is one coordinated policy revision,
not separate per-app decisions. Resolve the new version against all affected
owned consumers and approved compatibility cohorts, update the policy and
affected manifests/locks, warm the new exact compile identities on Mac and
Dell through Gate, and revalidate before admitting new-policy builds. Maintain
the previous policy for already-bound immutable revisions and explicit approved
compatibility exceptions; dormant owner migrations are not activated just to
change pins. Retain historical cache artifacts according to existing cache
retention, not as active dependency policy. Record old/new versions, policy
revision, affected consumer count, updated/pending locks, warmup successes and
failures, and actual subsequent reuse. Gate must never silently elect a newer
transitive version because a lock refresh happened to select it; support
precise target resolution for compatible transitive versions, with an exact
conflict when the resolver cannot honor the approved target.

Acceptance control: a newly published external version leaves admitted builds
on their approved version and produces a telemetry warning. A consumer trying
the unapproved version is deterministically repaired or rejected, never allowed
to silently split the ecosystem. A deliberate approved upgrade converges all
eligible consumers and warms both native caches; an incompatible version is
explicitly scoped, not silently upgraded. A build bound to an old explicit
revision is not rewritten.
