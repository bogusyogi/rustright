#!/bin/sh
# Scratch only: is the acceptance witness for the same-output-dependency mutation ever a witness on this runner?
ROOT=$(cd "$(dirname "$0")/.." && pwd)/qualification-gate; WORK=$(mktemp -d); export GOFLAGS=-buildvcs=false
cp -r "$ROOT/src" "$WORK/src"
sed -i.bak 's/ok \&\& (!found || when.After(latest)) {/ok \&\& false \&\& (!found || when.After(latest)) {/' "$WORK/src/standin.go"
cmp -s "$WORK/src/standin.go" "$ROOT/src/standin.go" && echo "NOT APPLIED"
(cd "$WORK/src" && go build -o "$WORK/gate-m" .); (cd "$ROOT/src" && go build -o "$WORK/gate-alt" -ldflags "-X main.version=9.9.9" . && go build -o "$WORK/gate-ok" .)
T=StandInWithRealCargo.test_a_comment_in_a_dependency_rebuilds_its_dependents_in_an_incremental_build
for i in 1 2 3; do
  (cd "$ROOT" && GATE_BIN="$WORK/gate-m" GATE_BIN_ALT="$WORK/gate-alt" python3 acceptance/test_gate.py $T >"$WORK/log" 2>&1); echo "mutated gate, round $i: exit $? (non-zero would mean the mutation is caught)"; grep -E "^(FAIL|OK|Ran|AssertionError)" "$WORK/log" | cut -c1-300
done
(cd "$ROOT" && GATE_BIN="$WORK/gate-ok" GATE_BIN_ALT="$WORK/gate-alt" python3 acceptance/test_gate.py $T >"$WORK/log" 2>&1); echo "unbroken gate: exit $?"
rustc -V; df -T "${TMPDIR:-/tmp}" 2>/dev/null || df "${TMPDIR:-/tmp}"
