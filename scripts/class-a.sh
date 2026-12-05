#!/usr/bin/env bash
# Class A for RustRight: the checks that compile nothing and run no RightKit code. The gate runs these before it calls
# the broker for an app build, and the broker's own build runs them first (scripts/bootstrap-*). Stops on the first red
# check. Cargo is the toolchain's own, called by the absolute path `rustup which cargo` reports.
set -euo pipefail
cd "$(dirname "$0")/.."

step() { printf '== %s\n' "$1"; }
fail() { printf 'class-a: %s\n' "$1" >&2; exit 1; }

CARGO=$(rustup which cargo) || fail 'rustup which cargo failed'
[[ -x "$CARGO" ]] || fail "rustup gave no executable cargo: $CARGO"
# cargo-deny is a cargo subcommand: it is found beside the toolchain's own cargo.
PATH="$(dirname "$CARGO"):$PATH"
export PATH

step 'cargo fmt --check'
"$CARGO" fmt --all -- --check

step 'cargo deny check'
# A host whose cargo-deny is not beside cargo names it (the broker's digest-pinned tool) in RUSTRIGHT_CARGO_DENY.
# Without GIT_DIR/GIT_WORK_TREE/GIT_INDEX_FILE: a snapshot build exports them for the tracked-file check below, and cargo-deny's own
# advisory-database git must not see them.
if [[ -n "${RUSTRIGHT_CARGO_DENY:-}" ]]; then env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE "$RUSTRIGHT_CARGO_DENY" check; else env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE "$CARGO" deny check; fi

step 'advisory exceptions: ci/advisory-exceptions.json, deny.toml [advisories].ignore, .cargo/audit.toml ignore'
# The ignore list under the [advisories] table only (not, say, [licenses.private] ignore = true): from its `ignore =`
# line to the line holding the closing bracket.
ignore_ids() { awk '/^\[/{adv = ($0 ~ /^\[advisories\][[:space:]]*$/)} adv && /^ignore[[:space:]]*=/{p=1} p{print} p && /]/{p=0}' "$1" | grep -oE 'RUSTSEC-[0-9]{4}-[0-9]{4}' | sort -u || true; }
ci_ids=$(grep -v '"_comment"' ci/advisory-exceptions.json | grep -oE 'RUSTSEC-[0-9]{4}-[0-9]{4}' | sort -u || true)
deny_ids=$(ignore_ids deny.toml)
audit_ids=$(ignore_ids .cargo/audit.toml)
[[ "$ci_ids" == "$deny_ids" ]] || fail "deny.toml [advisories].ignore differs from ci/advisory-exceptions.json (ci: [$ci_ids], deny: [$deny_ids])"
[[ "$ci_ids" == "$audit_ids" ]] || fail "the .cargo/audit.toml ignore list differs from ci/advisory-exceptions.json (ci: [$ci_ids], audit: [$audit_ids])"

step 'gate cache bypass: none in tracked files'
bash scripts/check-gate-cache-bypass.sh

echo 'class-a: green'
