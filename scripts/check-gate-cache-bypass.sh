#!/usr/bin/env bash
# Fails when a tracked file runs or records the RightKit gate with its cache bypass. The bypass is owner-terminal-only
# (Adrian's decision, rightkit#1265): never written into a tracked file, never run by an agent. The patterns are built
# from pieces so this file does not match itself.
set -euo pipefail
cd "$(dirname "$0")/.."

flag='--no''-cache'
env_off='RK_GATE_CACHE''=0'
# 6 December 2026: these immutable audit records quote retired commands as
# historical evidence. Keep checking all other tracked files, including scripts
# and any new files under the audit directory.
scope=(.
  ':(exclude)docs/audits/loop-2026-11-10/SSOT.md'
  ':(exclude)docs/audits/loop-2026-11-10/ssot-data/commit-analysis-rightkit-3.csv'
  ':(exclude)docs/audits/loop-2026-11-10/ssot-data/commit-analysis-rustright-1.csv'
  ':(exclude)docs/audits/loop-2026-11-10/ssot-data/promises.csv'
  ':(exclude)docs/audits/loop-2026-11-10/ssot-data/requests.jsonl'
)
scan() {
  local result=0
  git grep -n -I -F -e "$1" -- "${scope[@]}" || result=$?
  [[ "$result" -le 1 ]]
}
env_hits=$(scan "$env_off")
flag_hits=$(scan "$flag")
hits="$env_hits"$'\n'"$(printf '%s\n' "$flag_hits" | grep -i gate || true)"
hits="$(printf '%s\n' "$hits" | sed '/^$/d')"
if [[ -n "$hits" ]]; then
  echo "gate cache bypass in tracked files; it is owner-terminal-only (rightkit#1265), remove it:" >&2
  echo "$hits" >&2
  exit 1
fi
echo "gate cache bypass: none in tracked files"
