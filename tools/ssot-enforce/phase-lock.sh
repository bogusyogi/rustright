#!/usr/bin/env bash
# Owner-terminal phase lock across BOTH RustRight and RightKit (macOS).
#
# Subcommands:
#   phase1          TEST_ONLY       lock oracle + production files in both repos, allow test edits only
#   phase2          PROD_FIX_ONLY   lock oracle + test/SSOT files in both repos, allow production fixes only
#   pin-rk <SHA40>  OWNER PIN STEP  validate RightKit commit + prepare_pair.py, update RustRight's 3 PINs, reseal & re-lock phase2
#   unlock          UNLOCK BOTH     clear all uchg flags and phase edits.protect / gate.rules across both repos
#   status          STATUS          show active phase, uchg counts, lg-guard status, and lock verification across both repos
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
RIGHTKIT_ROOT="${RIGHTKIT_ROOT:-/Volumes/D/claude/rightkit}"
cd "$REPO_ROOT"

export PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$HOME/go/bin:$PATH"

LOCK_FILE=".ssot-phase.lock.json"
PYDANTIC_SPEC='pydantic>=2.10'
GATE_RULES_JSON='[{"match":"(\\bchflags\\b|os\\.chflags|phase-lock\\.sh\\s+(phase1|phase2|unlock|pin-rk))","decision":"deny","reason":"Kernel lock flags and phase transitions can only be run from the owner terminal via phase-lock.sh"}]'

require_owner_tty() {
  if [[ ! ( -t 0 && -t 1 ) ]]; then
    echo "Refused: phase transitions must run from the owner's interactive Terminal." >&2
    exit 1
  fi
  # Walk ancestor process chain to reject agent-spawned PTYs (Antigravity agy --hub, claude -p, codex exec, pi).
  local pid="$$" args=""
  while [[ -n "$pid" && "$pid" -gt 1 ]]; do
    args="$(ps -o args= -p "$pid" 2>/dev/null || true)"
    if [[ "$args" == *"/Helpers/agy --hub"* || "$args" == *"claude -p"* || "$args" == *"codex exec"* || "$args" == *"/bin/pi "* ]]; then
      echo "Refused: phase transitions cannot run from an AI agent subprocess ($args)." >&2
      exit 1
    fi
    pid="$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ' || true)"
  done
}

ensure_git_exclude() {
  local repo="$1"
  local exclude="$repo/.git/info/exclude"
  mkdir -p "$(dirname "$exclude")"
  touch "$exclude"
  if ! grep -qxF "$LOCK_FILE" "$exclude"; then
    printf '%s\n' "$LOCK_FILE" >> "$exclude"
  fi
}

# ------------------------ RustRight file lists ------------------------

list_rr_oracle_files() {
  (
    cd "$REPO_ROOT"
    {
      [[ -d acceptance/original-source ]] && find acceptance/original-source -type f
      [[ -d tools/ssot-enforce ]] && find tools/ssot-enforce -type f ! -path '*/__pycache__/*'
      for f in \
        acceptance/ssot/manifest-lock.json \
        acceptance/ssot/catalogue/requirements.json \
        "$LOCK_FILE"; do
        [[ -f "$f" ]] && printf '%s\n' "$f"
      done
    } | sort -u
  )
}

list_rr_prod_files() {
  (
    cd "$REPO_ROOT"
    {
      [[ -d qualification-gate/src ]] && find qualification-gate/src -type f -name '*.go' \
        ! -name '*_test.go' \
        ! -path 'qualification-gate/src/e2e/testdata/*' \
        ! -path 'qualification-gate/src/lab/*' \
        ! -path 'qualification-gate/src/bench/*' \
        ! -path 'qualification-gate/src/selfcheck/*'
      for f in qualification-gate/src/go.mod qualification-gate/src/go.sum; do
        [[ -f "$f" ]] && printf '%s\n' "$f"
      done
    } | sort -u
  )
}

list_rr_test_files() {
  (
    cd "$REPO_ROOT"
    {
      [[ -d qualification-gate/src ]] && find qualification-gate/src -type f -name '*_test.go'
      for d in qualification-gate/src/e2e/testdata qualification-gate/src/lab qualification-gate/src/bench qualification-gate/src/selfcheck; do
        [[ -d "$d" ]] && find "$d" -type f
      done
      [[ -d acceptance/ssot ]] && find acceptance/ssot -type f ! -path '*/__pycache__/*'
      [[ -f acceptance/run-findings.mjs ]] && printf '%s\n' "acceptance/run-findings.mjs"
    } | sort -u
  )
}

# ------------------------ RightKit file lists ------------------------

list_rk_oracle_files() {
  [[ -d "$RIGHTKIT_ROOT" ]] || return 0
  (
    cd "$RIGHTKIT_ROOT"
    {
      [[ -d docs/gate-acceptance ]] && find docs/gate-acceptance -type f
      for f in \
        .github/workflows/r22-qualification-proof.yml \
        infrastructure/rightkit-cli/internal/policy/policy.json \
        infrastructure/rightkit-cli/testdata/apps/configs/rust-library/.github/workflows/gate.yml \
        infrastructure/rightkit-cli/testdata/apps/tauri-multi/.github/workflows/gate.yml \
        packages/ci/manifest.mjs \
        packages/release/gate/gate-pin.mjs \
        scripts/ci/gate-tracker.mjs \
        "$LOCK_FILE"; do
        [[ -f "$f" ]] && printf '%s\n' "$f"
      done
    } | sort -u
  )
}

list_rk_test_files() {
  [[ -d "$RIGHTKIT_ROOT" ]] || return 0
  (
    cd "$RIGHTKIT_ROOT"
    {
      git ls-files -- \
        'scripts/ci/hosted/gate-ssot-*' \
        'infrastructure/rightkit-cli/testdata/**' \
        '*.test.mjs' '**/*.test.mjs' \
        '*.test.js' '**/*.test.js' \
        '*.test.cjs' '**/*.test.cjs' \
        '*.test.ts' '**/*.test.ts' \
        '*.spec.mjs' '**/*.spec.mjs' \
        '*.spec.ts' '**/*.spec.ts' \
        '*_test.go' '**/*_test.go'
    } | sort -u
  )
}

list_rk_prod_files() {
  [[ -d "$RIGHTKIT_ROOT" ]] || return 0
  (
    cd "$RIGHTKIT_ROOT"
    git ls-files -- 'packages/**' 'scripts/**' 'infrastructure/**' 'desktop-app-template/**' '.github/workflows/**' 'gate.json' \
      | grep -v -E '(\.test\.(mjs|js|cjs|ts)|\.spec\.(mjs|ts)|_test\.go|^scripts/ci/hosted/gate-ssot-|^infrastructure/rightkit-cli/testdata/|^packages/release/gate/gate-pin\.mjs$|^packages/ci/manifest\.mjs$|^\.github/workflows/r22-qualification-proof\.yml$|^infrastructure/rightkit-cli/internal/policy/policy\.json$)' \
      | sort -u || true
  )
}

# ------------------------ uchg helpers ------------------------

clear_uchg_in_dir() {
  local dir="$1"
  [[ -d "$dir" ]] || return 0
  find "$dir" -not -path '*/.git/*' -not -path '*/node_modules/*' -flags +uchg -exec chflags nouchg {} + 2>/dev/null || true
}

clear_uchg_all() {
  clear_uchg_in_dir "$REPO_ROOT"
  clear_uchg_in_dir "$RIGHTKIT_ROOT"
}

apply_uchg_in() {
  local repo="$1"
  local f
  while IFS= read -r f; do
    if [[ -n "$f" && -e "$repo/$f" ]]; then
      chflags uchg "$repo/$f"
      printf '%s\n' "$f"
    fi
  done
}

count_uchg() {
  local p c n=0
  for p in "$@"; do
    if [[ -e "$p" ]]; then
      c=$(find "$p" -not -path '*/.git/*' -not -path '*/node_modules/*' -type f -flags +uchg 2>/dev/null | wc -l | tr -d ' ') || c=0
      n=$((n + ${c:-0}))
    fi
  done
  printf '%s\n' "$n"
}

active_phase() {
  local lf="$1/$LOCK_FILE"
  if [[ -f "$lf" ]]; then
    python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("phase","unknown"))' "$lf" || echo unknown
  else
    echo none
  fi
}

cmd_phase1() {
  require_owner_tty
  ensure_git_exclude "$REPO_ROOT"
  [[ -d "$RIGHTKIT_ROOT/.git" ]] && ensure_git_exclude "$RIGHTKIT_ROOT"
  clear_uchg_all

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard reset-failures all || true
  fi

  uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py write-lock --repo "$REPO_ROOT" --phase TEST_ONLY --out "$LOCK_FILE"
  if [[ -d "$RIGHTKIT_ROOT/.git" ]]; then
    uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py write-lock --repo "$RIGHTKIT_ROOT" --phase TEST_ONLY --out "$LOCK_FILE"
  fi

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard config set edits.protect '["qualification-gate/src/go.mod","qualification-gate/src/go.sum","acceptance/original-source/**","acceptance/ssot/manifest-lock.json","acceptance/ssot/catalogue/requirements.json","tools/ssot-enforce/**",".ssot-phase.lock.json"]'
    lg-guard config set gate.rules "$GATE_RULES_JSON"
  fi

  local rr_applied rk_applied=0
  rr_applied=$({ list_rr_oracle_files; list_rr_prod_files; printf '%s\n' "$LOCK_FILE"; } | sort -u | apply_uchg_in "$REPO_ROOT" | wc -l | tr -d ' ')
  if [[ -d "$RIGHTKIT_ROOT/.git" ]]; then
    rk_applied=$({ list_rk_oracle_files; list_rk_prod_files; printf '%s\n' "$LOCK_FILE"; } | sort -u | apply_uchg_in "$RIGHTKIT_ROOT" | wc -l | tr -d ' ')
  fi

  echo "phase=TEST_ONLY"
  echo "rustright uchg-locked files: $rr_applied"
  echo "rightkit  uchg-locked files: $rk_applied"
}

cmd_phase2() {
  require_owner_tty
  ensure_git_exclude "$REPO_ROOT"
  [[ -d "$RIGHTKIT_ROOT/.git" ]] && ensure_git_exclude "$RIGHTKIT_ROOT"
  clear_uchg_all

  uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py write-lock --repo "$REPO_ROOT" --phase PROD_FIX_ONLY --out "$LOCK_FILE"
  if [[ -d "$RIGHTKIT_ROOT/.git" ]]; then
    uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py write-lock --repo "$RIGHTKIT_ROOT" --phase PROD_FIX_ONLY --out "$LOCK_FILE"
  fi

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard config set edits.protect '["qualification-gate/src/**/*_test.go","qualification-gate/src/e2e/testdata/**","acceptance/**","tools/ssot-enforce/**",".ssot-phase.lock.json"]'
    lg-guard config set gate.rules "$GATE_RULES_JSON"
  fi

  local rr_applied rk_applied=0
  rr_applied=$({ list_rr_oracle_files; list_rr_test_files; printf '%s\n' "$LOCK_FILE"; } | sort -u | apply_uchg_in "$REPO_ROOT" | wc -l | tr -d ' ')
  if [[ -d "$RIGHTKIT_ROOT/.git" ]]; then
    rk_applied=$({ list_rk_oracle_files; list_rk_test_files; printf '%s\n' "$LOCK_FILE"; } | sort -u | apply_uchg_in "$RIGHTKIT_ROOT" | wc -l | tr -d ' ')
  fi

  echo "phase=PROD_FIX_ONLY"
  echo "rustright uchg-locked files: $rr_applied"
  echo "rightkit  uchg-locked files: $rk_applied"
  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard status || true
  fi
}

cmd_pin_rk() {
  require_owner_tty
  local new_sha="${1:-}"
  if [[ ! "$new_sha" =~ ^[0-9a-f]{40}$ ]]; then
    echo "Refused: usage: $(basename "${BASH_SOURCE[0]}") pin-rk <40-char-rightkit-base-sha>" >&2
    exit 2
  fi
  local rk_head rk_dirty
  rk_head="$(git -C "$RIGHTKIT_ROOT" rev-parse HEAD)"
  rk_dirty="$(git -C "$RIGHTKIT_ROOT" status --porcelain)"
  if [[ "$rk_head" != "$new_sha" || -n "$rk_dirty" ]]; then
    echo "Refused: RightKit at $RIGHTKIT_ROOT must be clean at $new_sha (found HEAD=$rk_head dirty='$rk_dirty')" >&2
    exit 2
  fi

  clear_uchg_all

  python3 - "$REPO_ROOT" "$new_sha" <<'PY'
import re, sys
from pathlib import Path

root = Path(sys.argv[1])
new_sha = sys.argv[2]

targets = [
    (root / ".github/workflows/consolidated-gate-qualification.yml",
     r"(repository:\s*bogusyogi/rightkit\s+ref:\s*)[0-9a-f]{40}",
     rf"\g<1>{new_sha}"),
    (root / "acceptance/ssot/consumers/run_consumers.py",
     r"^(PIN\s*=\s*['\"])[0-9a-f]{40}(['\"])",
     rf"\g<1>{new_sha}\g<2>"),
    (root / "acceptance/ssot/README.md",
     r"(RightKit checkout at `)[0-9a-f]{40}(`)",
     rf"\g<1>{new_sha}\g<2>"),
]
for path, pat, repl in targets:
    txt = path.read_text(encoding="utf-8")
    updated, n = re.subn(pat, repl, txt, count=1, flags=re.MULTILINE)
    if n != 1:
        raise SystemExit(f"Failed to update PIN in {path}")
    path.write_text(updated, encoding="utf-8")
PY

  # Dry-run prepare_pair.py to prove OLD_GATE anchor + PIN pairing succeed before resealing!
  local tmp_pair
  tmp_pair="$(mktemp -d /Volumes/D/scratch/rustright-ssot-runs/pin-rk-check.XXXXXX)"
  python3 "$REPO_ROOT/acceptance/ssot/consumers/prepare_pair.py" "$RIGHTKIT_ROOT" "$tmp_pair/pair" > "$tmp_pair/pair.json"
  rm -rf "$tmp_pair"

  (
    cd "$REPO_ROOT/acceptance/ssot"
    python3 tools/refresh_catalogue.py >/dev/null
    python3 tools/verify_pack.py --seal --json >/dev/null
    python3 tools/render.py >/dev/null
    python3 tools/verify_pack.py --json
  )
  uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/verify_exit_gate.py verify-pins --repo "$REPO_ROOT" --rightkit "$RIGHTKIT_ROOT" --expected-pin "$new_sha"

  cmd_phase2
}

cmd_unlock() {
  require_owner_tty
  clear_uchg_all

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard config unset edits.protect || true
    lg-guard config unset gate.rules || true
  fi

  echo "Unlocked all uchg flags across RustRight and RightKit and cleared phase edits.protect / gate.rules."
}

cmd_status() {
  echo "rustright active phase: $(active_phase "$REPO_ROOT")"
  echo "  qualification-gate/src uchg: $(count_uchg "$REPO_ROOT/qualification-gate/src")"
  echo "  acceptance uchg:             $(count_uchg "$REPO_ROOT/acceptance")"
  echo "  tools/ssot-enforce uchg:     $(count_uchg "$REPO_ROOT/tools/ssot-enforce")"
  if [[ -f "$REPO_ROOT/$LOCK_FILE" ]]; then
    uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py verify-lock --repo "$REPO_ROOT" --lock "$LOCK_FILE"
  fi
  if [[ -d "$RIGHTKIT_ROOT/.git" ]]; then
    echo "rightkit active phase:  $(active_phase "$RIGHTKIT_ROOT")"
    echo "  rightkit total uchg:         $(count_uchg "$RIGHTKIT_ROOT")"
    if [[ -f "$RIGHTKIT_ROOT/$LOCK_FILE" ]]; then
      uv run --with "$PYDANTIC_SPEC" python tools/ssot-enforce/enforce_phase.py verify-lock --repo "$RIGHTKIT_ROOT" --lock "$LOCK_FILE"
    fi
  fi
  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard status || true
  fi
}

usage() {
  echo "usage: $(basename "${BASH_SOURCE[0]}") phase1 | phase2 | pin-rk <40-char-sha> | unlock | status" >&2
}

case "${1:-}" in
  phase1) cmd_phase1 ;;
  phase2) cmd_phase2 ;;
  pin-rk) shift; cmd_pin_rk "${1:-}" ;;
  unlock) cmd_unlock ;;
  status) cmd_status ;;
  *) usage; exit 2 ;;
esac
