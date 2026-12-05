#!/bin/sh
# Keeps STATUS.md and PENDING.md fresh: re-stamps both and regenerates the live table every 5 minutes, and
# commits and pushes exactly those two files (by pathspec, never anything else) every 30 minutes.
# Run detached from the repository root: nohup sh tools/status-loop.sh >/dev/null 2>&1 &
cd "$(dirname "$0")/.." || exit 1
n=0
while true; do
  python3 tools/status-refresh.py >> "${RR_REFRESH_LOG:-/tmp/rustright-status-refresh.log}" 2>&1
  n=$((n + 1))
  if [ $((n % 6)) -eq 0 ]; then
    git commit -q -m "docs: status refresh [skip ci]" -- STATUS.md PENDING.md 2>/dev/null && git push -q origin main 2>/dev/null
  fi
  sleep 300
done
