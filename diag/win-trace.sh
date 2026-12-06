#!/bin/sh
# Scratch only. Runs the acceptance tests against a traced gate until one job reads as unknown.
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)/qualification-gate
python3 "$(dirname "$0")/trace-patch.py" "$ROOT" || exit 1
export GOFLAGS=-buildvcs=false
(cd "$ROOT/src" && go build -o "$ROOT/gate-traced.exe" .) || exit 1
cd "$ROOT"
n=0; bad=0
while [ $n -lt ${ROUNDS:-3} ]; do
  n=$((n+1))
  GATE_BIN="$ROOT/gate-traced.exe" python3 -m unittest discover -s acceptance -p 'test_*.py' ${PICK:-} >round.log 2>&1; code=$?
  grep -E "^(FAIL|ERROR|AssertionError|Ran|OK|FAILED)" round.log | cut -c1-300
  if grep -q "==== DIAG" round.log; then sed -n '/==== DIAG/,/==== END DIAG/p' round.log; bad=1; fi
  [ $code = 0 ] || bad=1
done
exit $bad
