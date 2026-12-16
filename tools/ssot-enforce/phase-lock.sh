#!/usr/bin/env bash
# Owner-terminal phase lock across BOTH RustRight and RightKit (macOS).
#
# Invariants enforced:
#   1. Both RustRight (qualification-gate/src/go.mod) and RightKit (packages/release/gate/gate-pin.mjs)
#      git checkouts are MANDATORY for phase1/phase2/pin-rk and identity-checked.
#   2. Any current-version outgoing lock is verified for forbidden-zone drift (legacy locks without
#      classifier_version=2 or .ssot-phase.uchg.list migrate cleanly), and BOTH repos are validated
#      (clean trees, intended revisions, OLD_GATE pins, dry-run lock staging) BEFORE any uchg flag changes.
#   3. Protected file sets come strictly from `enforce_phase.py list-zone` (single source of truth).
#   4. Unrelated pre-existing uchg flags are preserved: only paths flipped from unlocked -> uchg
#      by this tool are recorded in `.ssot-phase.uchg.list` and released on transition/unlock.
#   5. Uses macOS bash 3.2-safe EXIT traps for rollback on failure in both transition_phase and pin-rk.
#
# Subcommands:
#   phase1 --expect-rr <SHA40> --expect-rk <SHA40>   TEST_ONLY (locks oracle + prod in both repos)
#   phase2 --expect-rr <SHA40> --expect-rk <SHA40>   PROD_FIX_ONLY (locks oracle + test in both repos)
#   pin-rk <SHA40>                                   update RustRight's RightKit PINs, verify prepare_pair.py & reseal (full rollback + relock on error); leaves RustRight ready to commit & run phase2
#   unlock                                           release ONLY phase-lock-managed uchg flags and lg-guard rules
#   status                                           show active phase, uchg counts, lg-guard status, and verify-lock across both repos
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
RIGHTKIT_ROOT="${RIGHTKIT_ROOT:-/Volumes/D/claude/rightkit}"
cd "$REPO_ROOT"

export PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$HOME/go/bin:$PATH"

LOCK_FILE=".ssot-phase.lock.json"
UCHG_LIST=".ssot-phase.uchg.list"
UV_DEPS=(--with 'pydantic>=2.10' --with 'PyYAML==6.0.3')
CURRENT_CLASSIFIER_VER=2
GATE_RULES_JSON='[{"match":"(\\bchflags\\b|os\\.chflags|phase-lock\\.sh\\s+(phase1|phase2|unlock|pin-rk))","decision":"deny","reason":"Kernel lock flags and phase transitions can only be run from the owner terminal via phase-lock.sh"}]'

LAST_APPLIED_COUNT=0
_STAGE_DIR=""
_TRANSITION_OK=0
_TRANSITION_MUTATED=0
_PREV_RR_LOCK=0
_PREV_RK_LOCK=0
_PREV_RR_LIST=0
_PREV_RK_LIST=0
_PIN_TMP_DIR=""
_PIN_HAD_PREV_LOCK=0
_PIN_OK=0

run_py() {
  uv run "${UV_DEPS[@]}" python "$@"
}

require_non_agent_process() {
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

require_owner_tty() {
  if [[ ! ( -t 0 && -t 1 ) ]]; then
    echo "Refused: phase transitions must run from the owner's interactive Terminal." >&2
    exit 1
  fi
  require_non_agent_process
}

require_both_repos() {
  if [[ ! -e "$REPO_ROOT/.git" || ! -f "$REPO_ROOT/qualification-gate/src/go.mod" ]]; then
    echo "Refused: valid RustRight git checkout missing at $REPO_ROOT" >&2
    exit 2
  fi
  if [[ ! -e "$RIGHTKIT_ROOT/.git" || ! -f "$RIGHTKIT_ROOT/packages/release/gate/gate-pin.mjs" ]]; then
    echo "Refused: valid RightKit git checkout missing at $RIGHTKIT_ROOT (both repos are mandatory)" >&2
    exit 2
  fi
}

ensure_git_exclude() {
  local repo="$1"
  local exclude="$repo/.git/info/exclude"
  mkdir -p "$(dirname "$exclude")"
  touch "$exclude"
  local entry
  for entry in "$LOCK_FILE" "$UCHG_LIST"; do
    if ! grep -qxF "$entry" "$exclude"; then
      printf '%s\n' "$entry" >> "$exclude"
    fi
  done
}

file_has_uchg() {
  local flags
  flags="$(stat -f '%Sf' "$1" 2>/dev/null || true)"
  [[ ",$flags," == *",uchg,"* ]]
}

active_phase() {
  local lf="$1/$LOCK_FILE"
  if [[ -f "$lf" ]]; then
    python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("phase","unknown"))' "$lf" || echo unknown
  else
    echo none
  fi
}

lock_classifier_version() {
  local lf="$1/$LOCK_FILE"
  if [[ -f "$lf" ]]; then
    python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("classifier_version",0))' "$lf" 2>/dev/null || echo 0
  else
    echo 0
  fi
}

list_zone_files() {
  local repo="$1"
  local expect_kind="$2"
  shift 2
  local args=(--repo "$repo" --expect-kind "$expect_kind")
  local z
  for z in "$@"; do
    args+=(--zone "$z")
  done
  run_py "$REPO_ROOT/tools/ssot-enforce/enforce_phase.py" list-zone "${args[@]}"
}

# Release ONLY uchg flags recorded in .ssot-phase.uchg.list (never guesses or strips unrelated
# pre-existing uchg flags when a legacy lock lacks an inventory). Always unlocks .ssot-phase.lock.json itself.
clear_managed_uchg_in() {
  require_non_agent_process
  local repo="$1"
  local expect_kind="$2"
  local list_path="$repo/$UCHG_LIST"
  local lock_path="$repo/$LOCK_FILE"
  if [[ -e "$list_path" ]]; then
    chflags nouchg "$list_path" 2>/dev/null || true
    while IFS= read -r rel; do
      if [[ -n "$rel" && -e "$repo/$rel" ]] && file_has_uchg "$repo/$rel"; then
        chflags nouchg "$repo/$rel"
      fi
    done < "$list_path"
    rm -f "$list_path"
  elif [[ -f "$lock_path" ]]; then
    echo "Note: legacy $expect_kind lock has no $UCHG_LIST; unlocking $LOCK_FILE only (preserving any pre-existing uchg flags)." >&2
  fi
  if [[ -e "$lock_path" ]]; then
    chflags nouchg "$lock_path" 2>/dev/null || true
  fi
}

# Apply uchg to every relative path in file_list_path ($2), recording ONLY files that were not
# already uchg-flagged. Sets LAST_APPLIED_COUNT directly (no subshell, preserving set -e).
apply_uchg_in() {
  require_non_agent_process
  local repo="$1"
  local file_list_path="$2"
  local list_path="$repo/$UCHG_LIST"
  : > "$list_path"
  local rel count=0
  while IFS= read -r rel; do
    if [[ -n "$rel" && -e "$repo/$rel" ]]; then
      if ! file_has_uchg "$repo/$rel"; then
        chflags uchg "$repo/$rel"
        printf '%s\n' "$rel" >> "$list_path"
        count=$((count + 1))
      fi
    fi
  done < "$file_list_path"
  if [[ -e "$repo/$LOCK_FILE" ]]; then
    chflags uchg "$repo/$LOCK_FILE"
  fi
  chflags uchg "$list_path"
  LAST_APPLIED_COUNT="$count"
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

parse_expect_flags() {
  EXPECT_RR=""
  EXPECT_RK=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --expect-rr)
        if [[ $# -lt 2 ]]; then
          echo "Refused: --expect-rr requires a 40-char lowercase hex SHA argument" >&2
          exit 2
        fi
        EXPECT_RR="$2"
        shift 2
        ;;
      --expect-rk)
        if [[ $# -lt 2 ]]; then
          echo "Refused: --expect-rk requires a 40-char lowercase hex SHA argument" >&2
          exit 2
        fi
        EXPECT_RK="$2"
        shift 2
        ;;
      *)
        echo "Refused: unknown option '$1'" >&2
        exit 2
        ;;
    esac
  done
  if [[ -n "$EXPECT_RR" && ! "$EXPECT_RR" =~ ^[0-9a-f]{40}$ ]]; then
    echo "Refused: --expect-rr must be a 40-char lowercase hex SHA" >&2
    exit 2
  fi
  if [[ -n "$EXPECT_RK" && ! "$EXPECT_RK" =~ ^[0-9a-f]{40}$ ]]; then
    echo "Refused: --expect-rk must be a 40-char lowercase hex SHA" >&2
    exit 2
  fi
}

verify_outgoing_lock_if_current() {
  local repo="$1"
  local label="$2"
  if [[ ! -f "$repo/$LOCK_FILE" ]]; then
    return 0
  fi
  local ver
  ver="$(lock_classifier_version "$repo")"
  if [[ "$ver" == "$CURRENT_CLASSIFIER_VER" && -f "$repo/$UCHG_LIST" ]]; then
    run_py "$REPO_ROOT/tools/ssot-enforce/enforce_phase.py" verify-lock --repo "$repo" --lock "$LOCK_FILE" >/dev/null
  else
    echo "Note: migrating legacy $label lock (classifier_version=$ver) cleanly to classifier_version=$CURRENT_CLASSIFIER_VER." >&2
  fi
}

transition_phase() {
  local phase_name="$1"
  shift
  require_owner_tty
  require_both_repos
  parse_expect_flags "$@"
  if [[ -z "$EXPECT_RR" || -z "$EXPECT_RK" ]]; then
    echo "Refused: both --expect-rr <40-char-sha> and --expect-rk <40-char-sha> are required for phase transitions." >&2
    exit 2
  fi

  # Step 1: Verify any current-version outgoing lock did not drift in forbidden zones, then validate BOTH repos
  # and stage candidate locks + file lists BEFORE touching any uchg flag.
  verify_outgoing_lock_if_current "$REPO_ROOT" "rustright"
  verify_outgoing_lock_if_current "$RIGHTKIT_ROOT" "rightkit"

  _STAGE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/ssot-phase-stage.XXXXXX")"
  _TRANSITION_OK=0
  _TRANSITION_MUTATED=0
  _PREV_RR_LOCK=0
  _PREV_RK_LOCK=0
  _PREV_RR_LIST=0
  _PREV_RK_LIST=0
  cleanup_transition() {
    if [[ "${_TRANSITION_OK:-0}" -ne 1 ]]; then
      if [[ "${_TRANSITION_MUTATED:-0}" -eq 1 && -n "${_STAGE_DIR:-}" ]]; then
        echo "ERROR: phase transition failed mid-migration; restoring both repositories' previous lock states..." >&2
        clear_managed_uchg_in "$REPO_ROOT" rustright 2>/dev/null || true
        clear_managed_uchg_in "$RIGHTKIT_ROOT" rightkit 2>/dev/null || true
        if [[ "${_PREV_RR_LOCK:-0}" -eq 1 && -f "$_STAGE_DIR/prev-rr.lock.json" ]]; then
          cp "$_STAGE_DIR/prev-rr.lock.json" "$REPO_ROOT/$LOCK_FILE" 2>/dev/null || true
        else
          rm -f "$REPO_ROOT/$LOCK_FILE" 2>/dev/null || true
        fi
        if [[ "${_PREV_RK_LOCK:-0}" -eq 1 && -f "$_STAGE_DIR/prev-rk.lock.json" ]]; then
          cp "$_STAGE_DIR/prev-rk.lock.json" "$RIGHTKIT_ROOT/$LOCK_FILE" 2>/dev/null || true
        else
          rm -f "$RIGHTKIT_ROOT/$LOCK_FILE" 2>/dev/null || true
        fi
        if [[ "${_PREV_RR_LIST:-0}" -eq 1 && -f "$_STAGE_DIR/prev-rr.uchg.list" ]]; then
          apply_uchg_in "$REPO_ROOT" "$_STAGE_DIR/prev-rr.uchg.list" 2>/dev/null || true
        fi
        if [[ "${_PREV_RK_LIST:-0}" -eq 1 && -f "$_STAGE_DIR/prev-rk.uchg.list" ]]; then
          apply_uchg_in "$RIGHTKIT_ROOT" "$_STAGE_DIR/prev-rk.uchg.list" 2>/dev/null || true
        fi
      else
        echo "ERROR: phase transition did not complete cleanly; inspect ./tools/ssot-enforce/phase-lock.sh status" >&2
      fi
    fi
    if [[ -n "${_STAGE_DIR:-}" ]]; then
      rm -rf "$_STAGE_DIR"
    fi
  }
  trap cleanup_transition EXIT

  local rr_args=(--repo "$REPO_ROOT" --expect-kind rustright --phase "$phase_name" --require-clean --expect-commit "$EXPECT_RR" --out "$_STAGE_DIR/rr.lock.json")
  local rk_args=(--repo "$RIGHTKIT_ROOT" --expect-kind rightkit --phase "$phase_name" --require-clean --expect-commit "$EXPECT_RK" --out "$_STAGE_DIR/rk.lock.json")

  run_py "$REPO_ROOT/tools/ssot-enforce/enforce_phase.py" write-lock "${rr_args[@]}"
  run_py "$REPO_ROOT/tools/ssot-enforce/enforce_phase.py" write-lock "${rk_args[@]}"

  local lock_zones
  if [[ "$phase_name" == "TEST_ONLY" ]]; then
    lock_zones=(oracle prod)
  else
    lock_zones=(oracle test)
  fi
  list_zone_files "$REPO_ROOT" rustright "${lock_zones[@]}" > "$_STAGE_DIR/rr.files"
  list_zone_files "$RIGHTKIT_ROOT" rightkit "${lock_zones[@]}" > "$_STAGE_DIR/rk.files"

  # Snapshot both repositories' previous locks & managed uchg lists so any mid-migration failure rolls back both.
  if [[ -f "$REPO_ROOT/$LOCK_FILE" ]]; then
    cp "$REPO_ROOT/$LOCK_FILE" "$_STAGE_DIR/prev-rr.lock.json"
    _PREV_RR_LOCK=1
  fi
  if [[ -f "$RIGHTKIT_ROOT/$LOCK_FILE" ]]; then
    cp "$RIGHTKIT_ROOT/$LOCK_FILE" "$_STAGE_DIR/prev-rk.lock.json"
    _PREV_RK_LOCK=1
  fi
  if [[ -f "$REPO_ROOT/$UCHG_LIST" ]]; then
    cp "$REPO_ROOT/$UCHG_LIST" "$_STAGE_DIR/prev-rr.uchg.list"
    _PREV_RR_LIST=1
  fi
  if [[ -f "$RIGHTKIT_ROOT/$UCHG_LIST" ]]; then
    cp "$RIGHTKIT_ROOT/$UCHG_LIST" "$_STAGE_DIR/prev-rk.uchg.list"
    _PREV_RK_LIST=1
  fi

  # Step 2: Release previously phase-lock-managed uchg flags, write new locks, and apply uchg BEFORE lg-guard.
  _TRANSITION_MUTATED=1
  ensure_git_exclude "$REPO_ROOT"
  ensure_git_exclude "$RIGHTKIT_ROOT"
  clear_managed_uchg_in "$REPO_ROOT" rustright
  clear_managed_uchg_in "$RIGHTKIT_ROOT" rightkit

  cp "$_STAGE_DIR/rr.lock.json" "$REPO_ROOT/$LOCK_FILE"
  cp "$_STAGE_DIR/rk.lock.json" "$RIGHTKIT_ROOT/$LOCK_FILE"

  local rr_applied rk_applied
  apply_uchg_in "$REPO_ROOT" "$_STAGE_DIR/rr.files"
  rr_applied="$LAST_APPLIED_COUNT"
  apply_uchg_in "$RIGHTKIT_ROOT" "$_STAGE_DIR/rk.files"
  rk_applied="$LAST_APPLIED_COUNT"

  # Step 3: Update lg-guard rules (never leaves uchg unapplied if lg-guard warns).
  if command -v lg-guard >/dev/null 2>&1; then
    if [[ "$phase_name" == "TEST_ONLY" ]]; then
      lg-guard reset-failures all || true
      lg-guard config set edits.protect '["qualification-gate/src/**/*.go","qualification-gate/src/go.mod","qualification-gate/src/go.sum","acceptance/original-source/**","acceptance/ssot/tools/**","acceptance/ssot/controls/**","acceptance/ssot/manifest-lock.json","acceptance/ssot/catalogue/requirements.json","tools/ssot-enforce/**",".github/workflows/**","gate.json",".ssot-phase.lock.json",".ssot-phase.uchg.list"]' || echo "Warning: lg-guard edits.protect update failed" >&2
    else
      lg-guard config set edits.protect '["qualification-gate/src/**/*_test.go","qualification-gate/src/e2e/**","qualification-gate/src/lab/**","qualification-gate/src/bench/**","qualification-gate/src/selfcheck/**","qualification-gate/fixture-app/**","qualification-gate/sample-app/**","testkit/**",".github/**","gate.json","acceptance/**","tools/ssot-enforce/**",".ssot-phase.lock.json",".ssot-phase.uchg.list"]' || echo "Warning: lg-guard edits.protect update failed" >&2
    fi
    lg-guard config set gate.rules "$GATE_RULES_JSON" || echo "Warning: lg-guard gate.rules update failed" >&2
  fi

  _TRANSITION_OK=1
  echo "phase=$phase_name"
  echo "rustright newly uchg-locked files: $rr_applied (total zone files: $(wc -l < "$_STAGE_DIR/rr.files" | tr -d ' '))"
  echo "rightkit  newly uchg-locked files: $rk_applied (total zone files: $(wc -l < "$_STAGE_DIR/rk.files" | tr -d ' '))"
  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard status || true
  fi
}

cmd_pin_rk() {
  require_owner_tty
  require_both_repos
  local new_sha="${1:-}"
  if [[ ! "$new_sha" =~ ^[0-9a-f]{40}$ ]]; then
    echo "Refused: usage: $(basename "${BASH_SOURCE[0]}") pin-rk <40-char-rightkit-base-sha>" >&2
    exit 2
  fi
  local rk_head rk_dirty rr_dirty
  rk_head="$(git -C "$RIGHTKIT_ROOT" rev-parse HEAD)"
  rk_dirty="$(git -C "$RIGHTKIT_ROOT" status --porcelain)"
  rr_dirty="$(git -C "$REPO_ROOT" status --porcelain)"
  if [[ "$rk_head" != "$new_sha" || -n "$rk_dirty" ]]; then
    echo "Refused: RightKit at $RIGHTKIT_ROOT must be clean at $new_sha (found HEAD=$rk_head dirty='$rk_dirty')" >&2
    exit 2
  fi
  if [[ -n "$rr_dirty" ]]; then
    echo "Refused: RustRight at $REPO_ROOT must be clean before pin-rk (dirty='$rr_dirty')" >&2
    exit 2
  fi

  # Validate RightKit OLD_GATE pins BEFORE clearing any uchg flags.
  run_py - "$RIGHTKIT_ROOT" "$new_sha" <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, str(Path("tools/ssot-enforce").resolve()))
from enforce_phase import verify_rightkit_pins
errs = verify_rightkit_pins(Path(sys.argv[1]), pin_commit=sys.argv[2])
if errs:
    raise SystemExit("Refused: RightKit pin anchors broken: " + "; ".join(errs))
PY

  _PIN_TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/pin-rk-check.XXXXXX")"
  _PIN_HAD_PREV_LOCK=0
  local prev_phase=""
  if [[ -f "$REPO_ROOT/$LOCK_FILE" ]]; then
    _PIN_HAD_PREV_LOCK=1
    prev_phase="$(active_phase "$REPO_ROOT")"
    cp "$REPO_ROOT/$LOCK_FILE" "$_PIN_TMP_DIR/prev.lock.json"
    local prev_zones=(oracle test)
    [[ "$prev_phase" == "TEST_ONLY" ]] && prev_zones=(oracle prod)
    list_zone_files "$REPO_ROOT" rustright "${prev_zones[@]}" > "$_PIN_TMP_DIR/prev.files"
  fi

  _PIN_OK=0
  cleanup_pin_rk() {
    if [[ "${_PIN_OK:-0}" -ne 1 ]]; then
      echo "pin-rk failed; rolling back RustRight tracked files and restoring previous lock..." >&2
      git -C "$REPO_ROOT" checkout -- . 2>/dev/null || true
      if [[ "${_PIN_HAD_PREV_LOCK:-0}" -eq 1 && -n "${_PIN_TMP_DIR:-}" && -f "$_PIN_TMP_DIR/prev.lock.json" ]]; then
        cp "$_PIN_TMP_DIR/prev.lock.json" "$REPO_ROOT/$LOCK_FILE"
        apply_uchg_in "$REPO_ROOT" "$_PIN_TMP_DIR/prev.files" 2>/dev/null || true
      fi
    fi
    if [[ -n "${_PIN_TMP_DIR:-}" ]]; then
      rm -rf "$_PIN_TMP_DIR"
    fi
  }
  trap cleanup_pin_rk EXIT

  clear_managed_uchg_in "$REPO_ROOT" rustright
  rm -f "$REPO_ROOT/$LOCK_FILE"

  # Update all bogusyogi/rightkit checkout refs (regardless of key order) + run_consumers.py + README.md.
  run_py - "$REPO_ROOT" "$new_sha" <<'PY'
import re, sys
from pathlib import Path

root = Path(sys.argv[1])
new_sha = sys.argv[2]

wf_path = root / ".github/workflows/consolidated-gate-qualification.yml"
lines = wf_path.read_text(encoding="utf-8").splitlines(keepends=True)
updated_count = 0
for i, line in enumerate(lines):
    m_repo = re.match(r"^(\s+)repository:\s*['\"]?bogusyogi/rightkit['\"]?\s*(?:#.*)?$", line, re.IGNORECASE)
    if not m_repo:
        continue
    indent = len(m_repo.group(1))
    replaced = False
    for rng in (range(i - 1, -1, -1), range(i + 1, len(lines))):
        for j in rng:
            cand = lines[j]
            if not cand.strip() or cand.lstrip().startswith("#"):
                continue
            cur = len(cand) - len(cand.lstrip(" "))
            if cur < indent:
                break
            if cur == indent:
                m_ref = re.match(r"^(\s+ref:\s*['\"]?)[0-9a-f]{40}(['\"]?\s*(?:#.*)?\r?\n?)$", cand)
                if m_ref:
                    lines[j] = f"{m_ref.group(1)}{new_sha}{m_ref.group(2)}"
                    replaced = True
                    updated_count += 1
                    break
        if replaced:
            break
    if not replaced:
        raise SystemExit(f"Failed to locate literal 40-char ref for bogusyogi/rightkit checkout at {wf_path}:{i + 1}")
if updated_count < 1:
    raise SystemExit(f"No bogusyogi/rightkit checkout refs updated in {wf_path}")
wf_path.write_text("".join(lines), encoding="utf-8")

for path, pat, repl in (
    (root / "acceptance/ssot/consumers/run_consumers.py",
     r"^(PIN\s*=\s*['\"])[0-9a-f]{40}(['\"])",
     rf"\g<1>{new_sha}\g<2>"),
    (root / "acceptance/ssot/README.md",
     r"(RightKit checkout at `)[0-9a-f]{40}(`)",
     rf"\g<1>{new_sha}\g<2>"),
):
    txt = path.read_text(encoding="utf-8")
    updated, n = re.subn(pat, repl, txt, flags=re.MULTILINE)
    if n != 1:
        raise SystemExit(f"Expected exactly 1 PIN update in {path}, got {n}")
    path.write_text(updated, encoding="utf-8")
PY

  python3 "$REPO_ROOT/acceptance/ssot/consumers/prepare_pair.py" "$RIGHTKIT_ROOT" "$_PIN_TMP_DIR/pair" > "$_PIN_TMP_DIR/pair.json"

  (
    cd "$REPO_ROOT/acceptance/ssot"
    python3 tools/refresh_catalogue.py >/dev/null
    python3 tools/verify_pack.py --seal --json >/dev/null
    python3 tools/render.py >/dev/null
    python3 tools/verify_pack.py --json
  )
  run_py tools/ssot-enforce/verify_exit_gate.py verify-pins \
    --repo "$REPO_ROOT" --rightkit "$RIGHTKIT_ROOT" --expected-pin "$new_sha" --require-head-match

  _PIN_OK=1
  echo "Updated RustRight RightKit PIN to $new_sha, resealed, and verified prepare_pair.py."
  echo "Commit the updated PIN files in RustRight, then run: ./tools/ssot-enforce/phase-lock.sh phase2 --expect-rr <NEW_RR_SHA> --expect-rk $new_sha"
}

cmd_unlock() {
  require_owner_tty
  if [[ -e "$REPO_ROOT/.git" && -f "$REPO_ROOT/qualification-gate/src/go.mod" ]]; then
    clear_managed_uchg_in "$REPO_ROOT" rustright
    rm -f "$REPO_ROOT/$LOCK_FILE"
  fi
  if [[ -e "$RIGHTKIT_ROOT/.git" && -f "$RIGHTKIT_ROOT/packages/release/gate/gate-pin.mjs" ]]; then
    clear_managed_uchg_in "$RIGHTKIT_ROOT" rightkit
    rm -f "$RIGHTKIT_ROOT/$LOCK_FILE"
  else
    echo "Warning: RightKit checkout not found at $RIGHTKIT_ROOT; only RustRight was unlocked." >&2
  fi

  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard config unset edits.protect || true
    lg-guard config unset gate.rules || true
  fi

  echo "Released phase-lock-managed uchg flags (unrelated uchg flags preserved)."
}

cmd_status() {
  local rc=0
  echo "rustright active phase: $(active_phase "$REPO_ROOT")"
  echo "  qualification-gate/src uchg: $(count_uchg "$REPO_ROOT/qualification-gate/src")"
  echo "  testkit uchg:                $(count_uchg "$REPO_ROOT/testkit")"
  echo "  .github uchg:                $(count_uchg "$REPO_ROOT/.github")"
  echo "  acceptance uchg:             $(count_uchg "$REPO_ROOT/acceptance")"
  echo "  tools/ssot-enforce uchg:     $(count_uchg "$REPO_ROOT/tools/ssot-enforce")"
  if [[ -f "$REPO_ROOT/$LOCK_FILE" ]]; then
    run_py tools/ssot-enforce/enforce_phase.py verify-lock --repo "$REPO_ROOT" --lock "$LOCK_FILE" || rc=1
  fi
  if [[ -e "$RIGHTKIT_ROOT/.git" && -f "$RIGHTKIT_ROOT/packages/release/gate/gate-pin.mjs" ]]; then
    echo "rightkit active phase:  $(active_phase "$RIGHTKIT_ROOT")"
    echo "  rightkit total uchg:         $(count_uchg "$RIGHTKIT_ROOT")"
    if [[ -f "$RIGHTKIT_ROOT/$LOCK_FILE" ]]; then
      run_py tools/ssot-enforce/enforce_phase.py verify-lock --repo "$RIGHTKIT_ROOT" --lock "$LOCK_FILE" || rc=1
    fi
  else
    echo "rightkit active phase:  MISSING ($RIGHTKIT_ROOT)"
    rc=1
  fi
  if command -v lg-guard >/dev/null 2>&1; then
    lg-guard status || true
  fi
  return "$rc"
}

usage() {
  echo "usage: $(basename "${BASH_SOURCE[0]}") phase1 --expect-rr <SHA40> --expect-rk <SHA40> | phase2 --expect-rr <SHA40> --expect-rk <SHA40> | pin-rk <SHA40> | unlock | status" >&2
}

case "${1:-}" in
  phase1) shift; transition_phase TEST_ONLY "$@" ;;
  phase2) shift; transition_phase PROD_FIX_ONLY "$@" ;;
  pin-rk) shift; cmd_pin_rk "${1:-}" ;;
  unlock) cmd_unlock ;;
  status) cmd_status ;;
  *) usage; exit 2 ;;
esac
