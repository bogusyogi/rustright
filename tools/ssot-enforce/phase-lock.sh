#!/usr/bin/env bash
# Owner-terminal phase lock for RustRight's two-phase SSOT exit (macOS).
#
# Subcommands:
#   phase1  TEST_ONLY       lock oracle + production Go files, allow test edits only
#   phase2  PROD_FIX_ONLY   lock oracle + test files, allow production Go edits only
#   unlock                  clear all uchg flags and phase edits.protect / gate.rules
#   status                  show active phase, uchg counts, lg-guard status, lock verification
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO_ROOT"

export PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$HOME/go/bin:$PATH"

LOCK_FILE=".ssot-phase.lock.json"
PYDANTIC_SPEC='pydantic>=2.10'
GATE_RULES_JSON='[{"match":"\\bchflags\\b","decision":"deny","reason":"Kernel lock flags can only be changed from the owner terminal via phase-lock.sh"}]'

require_owner_tty() {
  if [[ ! ( -t 0 && -t 1 ) ]]; then
    echo "Refused: phase transitions must run from the owner's interactive Terminal." >&2
    exit 1
  fi
}

ensure_git_exclude() {
  local exclude=".git/info/exclude"
  mkdir -p "$(dirname "$exclude")"
  touch "$exclude"
  if ! grep -qxF "$LOCK_FILE" "$exclude"; then
    printf '%s\n' "$LOCK_FILE" >> "$exclude"
  fi
}

# Oracle files: frozen acceptance evidence and the enforcement tooling itself.
list_oracle_files() {
  {
    if [[ -d acceptance/original-source ]]; then
      find acceptance/original-source -type f
    fi
    local f
    for f in \
      acceptance/ssot/manifest-lock.json \
      acceptance/ssot/catalogue/requirements.json \
      tools/ssot-enforce/contracts.py \
      tools/ssot-enforce/enforce_phase.py \
      tools/ssot-enforce/phase-lock.sh \
      "$LOCK_FILE"; do
      if [[ -f "$f" ]]; then
        printf '%s\n' "$f"
      fi
    done
  } | sort -u
}

# Production Go sources: non-test *.go under qualification-gate/src, minus e2e testdata, plus go.mod/go.sum.
list_prod_go_files() {
  {
    if [[ -d qualification-gate/src ]]; then
      find qualification-gate/src -type f -name '*.go' ! -name '*_test.go' ! -path 'qualification-gate/src/e2e/testdata/*'
    fi
    local f
    for f in qualification-gate/src/go.mod qualification-gate/src/go.sum; do
      if [[ -f "$f" ]]; then
        printf '%s\n' "$f"
      fi
    done
  } | sort -u
}

# Test files: *_test.go, e2e testdata, and the acceptance/ssot tree (minus __pycache__).
list_test_files() {
  {
    if [[ -d qualification-gate/src ]]; then
      find qualification-gate/src -type f -name '*_test.go'
    fi
    if [[ -d qualification-gate/src/e2e/testdata ]]; then
      find qualification-gate/src/e2e/testdata -type f
    fi
    if [[ -d acceptance/ssot ]]; then
      find acceptance/ssot -type f ! -path '*/__pycache__/*'
    fi
  } | sort -u
}

# Remove the uchg flag from every existing locked-candidate file. Never fails on missing or unflagged files.
clear_uchg() {
  local f
  {
    list_oracle_files
    list_prod_go_files
    list_test_files
    printf '%s\n' "$LOCK_FILE"
  } | sort -u | while IFS= read -r f; do
    if [[ -n "$f" && -e "$f" ]]; then
      chflags nouchg "$f" 2>/dev/null || true
    fi
  done
}

# Read relative paths from stdin; apply uchg to each existing file; echo each applied path.
apply_uchg() {
  local f
  while IFS= read -r f; do
    if [[ -n "$f" && -e "$f" ]]; then
      chflags uchg "$f"
      printf '%s\n' "$f"
    fi
  done
}

# Read strings from stdin (one per line); emit a JSON array.
build_json_array() {
  python3 -c 'import json,sys; print(json.dumps([l.strip() for l in sys.stdin if l.strip()]))'
}

# Count uchg-flagged regular files under the given paths (missing paths count as zero).
count_uchg() {
  local p c n=0
  for p in "$@"; do
    if [[ -e "$p" ]]; then
      c=$(find "$p" -type f -flags +uchg 2>/dev/null | wc -l | tr -d ' ') || c=0
      n=$((n + ${c:-0}))
    fi
  done
  printf '%s\n' "$n"
}

active_phase() {
  if [[ -f "$LOCK_FILE" ]]; then
    python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("phase","unknown"))' "$LOCK_FILE" || echo unknown
  else
    echo none
  fi
}

protect_list_phase1() {
  printf '%s\n' \
    'qualification-gate/src/go.mod' \
    'qualification-gate/src/go.sum' \
    'acceptance/original-source/**' \
    'acceptance/ssot/manifest-lock.json' \
    'acceptance/ssot/catalogue/requirements.json' \
    'tools/ssot-enforce/contracts.py' \
    'tools/ssot-enforce/enforce_phase.py' \
    'tools/ssot-enforce/phase-lock.sh' \
    "$LOCK_FILE"
  list_prod_go_files
}

cmd_phase1() {
  require_owner_tty
  ensure_git_exclude
  clear_uchg

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard reset-failures all || true
  fi

  uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py write-lock --phase TEST_ONLY --out "$LOCK_FILE"

  if command -v lg-guard >/dev/null 2>&1; then
    local protect_json
    protect_json="$(protect_list_phase1 | sort -u | build_json_array)"
    lg-guard config set edits.protect "$protect_json"
    lg-guard config set gate.rules "$GATE_RULES_JSON"
  fi

  local applied
  applied=$({
    list_oracle_files
    list_prod_go_files
    printf '%s\n' "$LOCK_FILE"
  } | sort -u | apply_uchg | wc -l | tr -d ' ')

  echo "phase=TEST_ONLY"
  echo "uchg-locked files: $applied"
  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard status || true
  fi
}

cmd_phase2() {
  require_owner_tty
  ensure_git_exclude
  clear_uchg

  uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py write-lock --phase PROD_FIX_ONLY --out "$LOCK_FILE"

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard config set edits.protect '["qualification-gate/src/**/*_test.go","qualification-gate/src/e2e/testdata/**","acceptance/**","tools/ssot-enforce/**",".ssot-phase.lock.json"]'
    lg-guard config set gate.rules "$GATE_RULES_JSON"
  fi

  local applied
  applied=$({
    list_oracle_files
    list_test_files
    printf '%s\n' "$LOCK_FILE"
  } | sort -u | apply_uchg | wc -l | tr -d ' ')

  echo "phase=PROD_FIX_ONLY"
  echo "uchg-locked files: $applied"
  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard status || true
  fi
}

cmd_unlock() {
  require_owner_tty
  clear_uchg

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard config unset edits.protect || true
    lg-guard config unset gate.rules || true
  fi

  echo "Unlocked all uchg flags and cleared phase edits.protect / gate.rules."
}

cmd_status() {
  echo "active phase: $(active_phase)"
  echo "uchg-flagged files:"
  echo "  qualification-gate/src: $(count_uchg qualification-gate/src)"
  echo "  acceptance: $(count_uchg acceptance)"
  echo "  tools/ssot-enforce: $(count_uchg tools/ssot-enforce)"
  echo "  $LOCK_FILE: $(count_uchg "$LOCK_FILE")"

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard status || true
  fi

  if [[ -f "$LOCK_FILE" ]]; then
    uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py verify-lock --lock "$LOCK_FILE"
  fi
}

usage() {
  echo "usage: $(basename "${BASH_SOURCE[0]}") phase1 | phase2 | unlock | status" >&2
}

case "${1:-}" in
  phase1) cmd_phase1 ;;
  phase2) cmd_phase2 ;;
  unlock) cmd_unlock ;;
  status) cmd_status ;;
  *) usage; exit 2 ;;
esac
