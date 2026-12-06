#!/bin/sh
# Scratch only. The acceptance suite, several times over, on the source as it is.
set -u
cd "$(dirname "$0")/../qualification-gate"
n=0; bad=0
while [ $n -lt ${ROUNDS:-2} ]; do
  n=$((n+1))
  python3 -m unittest discover -s acceptance >round.log 2>&1 || bad=1
  grep -E "^(Ran|OK|FAILED)" round.log; sed -n "/^=====/,/^Ran /p" round.log | cut -c1-600
done
exit $bad
