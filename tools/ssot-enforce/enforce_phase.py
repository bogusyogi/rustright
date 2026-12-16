#!/usr/bin/env python3
"""Kernel-of-trust style phase enforcement for SSOT work across RustRight & RightKit.

Zones (relative to the target repo root): oracle, prod, test.
TEST_ONLY locks prod+oracle; PROD_FIX_ONLY locks test+oracle. `run` launches a worker CLI,
then reverts every change outside the allowed globs or inside a locked zone.
"""

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import uuid
from datetime import datetime
from functools import lru_cache
from pathlib import Path
from typing import Literal
from zoneinfo import ZoneInfo

sys.path.insert(0, str(Path(__file__).resolve().parent))
from contracts import (  # noqa: E402
    PhaseLock,
    PhaseName,
    RepoKind,
    TreeSnapshot,
    WorkerKind,
    WorkerRunReceipt,
)

IST = ZoneInfo("Asia/Kolkata")
REPO_ROOT = Path(__file__).resolve().parents[2]
DEFAULT_RIGHTKIT_ROOT = Path("/Volumes/D/claude/rightkit")
LOCK_NAME = ".ssot-phase.lock.json"
DEFAULT_RECEIPT_DIR = Path("/Volumes/D/scratch/rustright-ssot-runs")
OLD_GATE_ANCHOR = "a29ce6bd5e55f1f4ac2633b27d38afd79e62393a"

Zone = Literal["oracle", "prod", "test"]

# RustRight paths
SRC = "qualification-gate/src/"
TESTDATA = SRC + "e2e/testdata/"
RR_ORACLE_PREFIXES = ("acceptance/original-source/", "tools/ssot-enforce/")
RR_ORACLE_FILES = frozenset(
    {
        "acceptance/ssot/manifest-lock.json",
        "acceptance/ssot/catalogue/requirements.json",
        LOCK_NAME,
    }
)
RR_TEST_PREFIXES = (
    "acceptance/ssot/",
    SRC + "lab/",
    SRC + "bench/",
    SRC + "selfcheck/",
)
RR_TEST_FILES = frozenset({"acceptance/run-findings.mjs"})

# RightKit paths (8 prepare_pair.py PINS + gate-acceptance oracle + SSOT/unit test files)
RK_PINS = (
    ".github/workflows/r22-qualification-proof.yml",
    "infrastructure/rightkit-cli/internal/policy/policy.json",
    "infrastructure/rightkit-cli/testdata/apps/configs/rust-library/.github/workflows/gate.yml",
    "infrastructure/rightkit-cli/testdata/apps/tauri-multi/.github/workflows/gate.yml",
    "packages/ci/manifest.mjs",
    "packages/release/gate/gate-pin.mjs",
    "docs/gate-acceptance/README.md",
    "docs/gate-acceptance/tracker.html",
)
RK_ORACLE_PREFIXES = ("docs/gate-acceptance/",)
RK_ORACLE_FILES = frozenset({*RK_PINS, "scripts/ci/gate-tracker.mjs", LOCK_NAME})
RK_TEST_PREFIXES = ("scripts/ci/hosted/gate-ssot-", "infrastructure/rightkit-cli/testdata/")
RK_TEST_SUFFIXES = (".test.mjs", ".test.js", ".test.cjs", ".test.ts", ".spec.mjs", ".spec.ts", "_test.go")

# Zone-to-field mapping on TreeSnapshot, and which zones each phase locks.
SHA_FIELD: dict[Zone, str] = {"prod": "prod_go_tree_sha", "test": "test_tree_sha", "oracle": "oracle_tree_sha"}
COUNT_FIELD: dict[Zone, str] = {"prod": "prod_file_count", "test": "test_file_count", "oracle": "oracle_file_count"}
FORBIDDEN: dict[str, tuple[Zone, ...]] = {"TEST_ONLY": ("prod", "oracle"), "PROD_FIX_ONLY": ("test", "oracle")}

RR_ORACLE_GLOBS = ("acceptance/original-source/**", "tools/ssot-enforce/**", *sorted(RR_ORACLE_FILES))
RR_PROD_GLOBS = (SRC + "**/*.go", SRC + "go.mod", SRC + "go.sum")
RR_TEST_GLOBS = (
    SRC + "**/*_test.go",
    SRC + "lab/**",
    SRC + "bench/**",
    SRC + "selfcheck/**",
    TESTDATA + "**",
    "acceptance/ssot/**",
    "acceptance/run-findings.mjs",
)

RK_ORACLE_GLOBS = ("docs/gate-acceptance/**", *sorted(RK_ORACLE_FILES))
RK_TEST_GLOBS = (
    "scripts/ci/hosted/gate-ssot-*",
    "infrastructure/rightkit-cli/testdata/**",
    "**/*.test.mjs",
    "**/*.test.js",
    "**/*.test.cjs",
    "**/*.test.ts",
    "**/*.spec.mjs",
    "**/*.spec.ts",
    "**/*_test.go",
)
RK_PROD_GLOBS = ("packages/**", "scripts/**", "infrastructure/**", "desktop-app-template/**", ".github/workflows/**", "gate.json")

PROMPTS: dict[str, str] = {
    "TEST_ONLY": (
        "PHASE: TEST_ONLY. This overrides any AGENTS.md instruction to 'fix immediately'. "
        "Production files and oracle files are kernel-locked read-only: any edit is reverted "
        "and the run is rejected. Write or fix ONLY tests inside your allowed globs. Reproducing "
        "a bug cleanly with a failing test and a passing good control IS a success; do not "
        "attempt to fix production code."
    ),
    "PROD_FIX_ONLY": (
        "PHASE: PROD_FIX_ONLY. This overrides any instruction to weaken, skip or edit tests. "
        "All test files, SSOT acceptance probes, and oracle/pin files are kernel-locked read-only: "
        "any edit is reverted and the run is rejected. Fix ONLY production code inside your "
        "allowed globs so the existing tests pass; never weaken tests."
    ),
}


def now_ist() -> str:
    return datetime.now(IST).strftime("%Y-%m-%d %H:%M IST")


def detect_repo_kind(repo_root: Path) -> RepoKind:
    if (repo_root / "packages/release/gate/gate-pin.mjs").is_file():
        return "rightkit"
    return "rustright"


def classify(rel: str, repo_kind: RepoKind = "rustright") -> Zone | None:
    if repo_kind == "rightkit":
        if any(rel.startswith(p) for p in RK_ORACLE_PREFIXES) or rel in RK_ORACLE_FILES:
            return "oracle"
        if any(rel.startswith(p) for p in RK_TEST_PREFIXES) or any(rel.endswith(s) for s in RK_TEST_SUFFIXES):
            return "test"
        if rel.startswith(("packages/", "scripts/", "infrastructure/", "desktop-app-template/", ".github/workflows/", "crates/")) or rel in (
            "gate.json",
            "package.json",
            "Cargo.toml",
            "Cargo.lock",
        ):
            return "prod"
        return None

    # Default: rustright
    if any(rel.startswith(p) for p in RR_ORACLE_PREFIXES) or rel in RR_ORACLE_FILES:
        return "oracle"
    if (
        rel.startswith(TESTDATA)
        or (rel.startswith(SRC) and rel.endswith("_test.go"))
        or any(rel.startswith(p) for p in RR_TEST_PREFIXES)
        or rel in RR_TEST_FILES
    ):
        return "test"
    if rel in (SRC + "go.mod", SRC + "go.sum") or (rel.startswith(SRC) and rel.endswith(".go")):
        return "prod"
    return None


@lru_cache(maxsize=None)
def glob_re(pattern: str) -> re.Pattern[str]:
    """`**/` = any directories (or none), `**` = anything, `*` = within a segment, `?` = one char."""
    out, i = [], 0
    while i < len(pattern):
        if pattern.startswith("**/", i):
            out.append("(?:.*/)?")
            i += 3
        elif pattern.startswith("**", i):
            out.append(".*")
            i += 2
        elif pattern[i] == "*":
            out.append("[^/]*")
            i += 1
        elif pattern[i] == "?":
            out.append("[^/]")
            i += 1
        else:
            out.append(re.escape(pattern[i]))
            i += 1
    return re.compile("".join(out) + r"\Z")


def matches_any(rel: str, globs: tuple[str, ...]) -> bool:
    return any(glob_re(g).match(rel) for g in globs)


# ---------------------------------------------------------------- git / hashing

def git(root: Path, *args: str) -> bytes:
    return subprocess.run(["git", "-C", str(root), *args], capture_output=True, check=True).stdout


def file_sha(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def list_files(root: Path) -> list[str]:
    """Tracked + untracked non-ignored files that exist on disk."""
    raw = git(root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
    names = {os.fsdecode(n) for n in raw.split(b"\0") if n}
    return sorted(n for n in names if (root / n).is_file())


def compute_snapshot(repo_root: Path, repo_kind: RepoKind | None = None) -> TreeSnapshot:
    """Per-zone sha256 over sorted (relpath, sha256(bytes)). The lock file itself is excluded
    from the oracle hash so a lock can embed the snapshot taken before it was written."""
    kind = repo_kind or detect_repo_kind(repo_root)
    lines: dict[Zone, list[str]] = {"prod": [], "test": [], "oracle": []}
    for rel in list_files(repo_root):
        zone = classify(rel, kind)
        if zone is not None and rel != LOCK_NAME:
            lines[zone].append(f"{rel}\0{file_sha(repo_root / rel)}\n")
    digest = {z: hashlib.sha256("".join(ls).encode()).hexdigest() for z, ls in lines.items()}
    return TreeSnapshot(
        repo_kind=kind,
        head_commit=git(repo_root, "rev-parse", "HEAD").decode().strip(),
        prod_go_tree_sha=digest["prod"],
        test_tree_sha=digest["test"],
        oracle_tree_sha=digest["oracle"],
        prod_file_count=len(lines["prod"]),
        test_file_count=len(lines["test"]),
        oracle_file_count=len(lines["oracle"]),
    )


def verify_rightkit_pins(repo_root: Path) -> list[str]:
    """Ensure prepare_pair.py's 8 PINS files still carry OLD_GATE_ANCHOR."""
    missing = []
    for name in RK_PINS:
        path = repo_root / name
        if not path.is_file():
            missing.append(f"{name}: missing")
        elif OLD_GATE_ANCHOR.encode("utf-8") not in path.read_bytes():
            missing.append(f"{name}: OLD_GATE anchor {OLD_GATE_ANCHOR[:12]} missing")
    return missing


def dirty_map(root: Path) -> dict[str, str]:
    """Pre/post-run git status: every modified, staged or untracked path -> content sha."""
    prefix = git(root, "rev-parse", "--show-prefix").decode().strip()
    tokens = git(root, "status", "--porcelain=v1", "-z", "--untracked-files=all").split(b"\0")
    result: dict[str, str] = {}
    i = 0
    while i < len(tokens):
        tok = tokens[i]
        i += 1
        if len(tok) < 4:
            continue
        paths = [os.fsdecode(tok[3:])]
        if tok[:1] in (b"R", b"C") or tok[1:2] in (b"R", b"C"):
            paths.append(os.fsdecode(tokens[i]))
            i += 1
        for p in paths:
            if p.startswith(prefix):
                rel = p[len(prefix):]
                full = root / rel
                result[rel] = file_sha(full) if full.is_file() else "<deleted>"
    return result


def drift(phase: PhaseName, locked: TreeSnapshot, live: TreeSnapshot) -> list[str]:
    msgs = []
    for zone in FORBIDDEN[phase]:
        if getattr(locked, SHA_FIELD[zone]) != getattr(live, SHA_FIELD[zone]):
            msgs.append(
                f"{zone} zone drifted: {getattr(locked, COUNT_FIELD[zone])} -> "
                f"{getattr(live, COUNT_FIELD[zone])} files, tree sha changed"
            )
    return msgs


# ---------------------------------------------------------------- lock handling

def resolve_in(root: Path, path: str | Path) -> Path:
    p = Path(path)
    return p if p.is_absolute() else root / p


def load_lock(path: Path) -> PhaseLock | None:
    return PhaseLock.model_validate_json(path.read_text()) if path.is_file() else None


def zone_globs(kind: RepoKind) -> tuple[tuple[str, ...], tuple[str, ...], tuple[str, ...]]:
    if kind == "rightkit":
        return RK_ORACLE_GLOBS, RK_PROD_GLOBS, RK_TEST_GLOBS
    return RR_ORACLE_GLOBS, RR_PROD_GLOBS, RR_TEST_GLOBS


def cmd_snapshot(args: argparse.Namespace) -> int:
    root = Path(args.repo).resolve()
    print(compute_snapshot(root).model_dump_json(indent=2))
    return 0


def cmd_write_lock(args: argparse.Namespace) -> int:
    root = Path(args.repo).resolve()
    kind = detect_repo_kind(root)
    if kind == "rightkit":
        if pin_errs := verify_rightkit_pins(root):
            print("Refused to lock RightKit with broken prepare_pair.py pins:\n  " + "\n  ".join(pin_errs), file=sys.stderr)
            return 2
    snap = compute_snapshot(root, kind)
    oracle_g, prod_g, test_g = zone_globs(kind)
    if args.phase == "TEST_ONLY":
        protected, allowed = (*prod_g, *oracle_g), test_g
    else:
        protected, allowed = (*test_g, *oracle_g), prod_g
    lock = PhaseLock(
        repo_kind=kind,
        phase=args.phase,
        candidate_commit=snap.head_commit,
        locked_at_ist=now_ist(),
        snapshot=snap,
        protected_globs=protected,
        allowed_globs=allowed,
    )
    out = resolve_in(root, args.out)
    out.write_text(lock.model_dump_json(indent=2) + "\n")
    print(f"wrote {out} ({kind} {args.phase} @ {snap.head_commit[:12]})")
    return 0


def cmd_verify_lock(args: argparse.Namespace) -> int:
    root = Path(args.repo).resolve()
    kind = detect_repo_kind(root)
    path = resolve_in(root, args.lock)
    lock = load_lock(path)
    if lock is None:
        print(f"lock missing: {path}", file=sys.stderr)
        return 2
    msgs = drift(lock.phase, lock.snapshot, compute_snapshot(root, kind))
    if kind == "rightkit":
        msgs.extend(verify_rightkit_pins(root))
    print(json.dumps({"repo_kind": kind, "phase": lock.phase, "ok": not msgs, "drift": msgs}, indent=2))
    return 1 if msgs else 0


# ---------------------------------------------------------------- run

def worker_command(worker: WorkerKind, phase_prompt: str) -> list[str]:
    if worker in ("claude-haiku", "claude-sonnet"):
        return [
            "claude", "-p", "--model", worker.split("-")[1], "--no-session-persistence",
            "--permission-mode", "acceptEdits", "--allowedTools", "Read,Write,Edit,Glob,Grep",
            "--append-system-prompt", phase_prompt,
        ]
    if worker == "pi-savant":
        # Read-only repository tools enabled (read,grep,find,ls — no bash/edit/write).
        return [
            "pi", "--provider", "subq", "--model", "subq-savant-latest",
            "--no-session", "--no-skills", "--tools", "read,grep,find,ls", "-p",
        ]
    return ["codex", "exec", "--skip-git-repo-check"]


def forbidden_overlap(pattern: str, phase: PhaseName, files: list[str], repo_kind: RepoKind = "rustright") -> str | None:
    """Conservative: reject a glob matching any existing forbidden-zone file, or whose
    wildcard-expanded sample path would land in a forbidden zone."""
    if pattern.startswith("/") or ".." in Path(pattern).parts:
        return "must be a repo-relative glob without '..'"
    forbidden = FORBIDDEN[phase]
    rx = glob_re(pattern)
    for rel in files:
        if classify(rel, repo_kind) in forbidden and rx.match(rel):
            return f"matches {classify(rel, repo_kind)} file {rel}"
    sample = re.sub(r"[*?]+", "x", pattern.replace("**/", "x/"))
    if classify(sample, repo_kind) in forbidden:
        return f"could create {classify(sample, repo_kind)} file such as {sample}"
    return None


def revert(root: Path, rel: str, backups: dict[str, bytes], tracked: set[str]) -> str | None:
    """Restore `rel` to its pre-run state; return an error string on failure."""
    path = root / rel
    try:
        if rel in backups:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(backups[rel])
        elif rel in tracked:
            git(root, "checkout", "HEAD", "--", rel)
        else:
            subprocess.run(["git", "-C", str(root), "rm", "-q", "--cached", "--ignore-unmatch", "--", rel],
                           capture_output=True, check=False)
            path.unlink(missing_ok=True)
    except (OSError, subprocess.CalledProcessError) as exc:
        return f"{rel}: revert failed: {exc}"
    return None


def cmd_run(args: argparse.Namespace) -> int:
    root = Path(args.repo).resolve()
    kind = detect_repo_kind(root)
    lock_path = resolve_in(root, args.lock)
    lock = load_lock(lock_path)
    if lock is None:
        print(f"lock missing: {lock_path}", file=sys.stderr)
        return 2
    before = compute_snapshot(root, kind)
    if msgs := drift(lock.phase, lock.snapshot, before):
        print("lock already violated:\n  " + "\n  ".join(msgs), file=sys.stderr)
        return 2
    if kind == "rightkit" and (pin_errs := verify_rightkit_pins(root)):
        print("RightKit prepare_pair.py pins already violated:\n  " + "\n  ".join(pin_errs), file=sys.stderr)
        return 2

    phase, worker = lock.phase, args.worker
    allow = tuple(args.allow)
    if not allow and worker != "pi-savant":
        print("at least one --allow GLOB is required", file=sys.stderr)
        return 2
    files = list_files(root)
    for glob in allow:
        if reason := forbidden_overlap(glob, phase, files, kind):
            print(f"--allow {glob!r} rejected: {reason}", file=sys.stderr)
            return 2
    effective_allow = () if worker == "pi-savant" else allow

    prompt_file = Path(args.prompt_file)
    if not prompt_file.is_file():
        print(f"prompt file missing: {prompt_file}", file=sys.stderr)
        return 2
    user_prompt = prompt_file.read_text()
    phase_prompt = PROMPTS[phase]
    stdin = user_prompt if worker.startswith("claude") else f"{phase_prompt}\n\n{user_prompt}"

    lock_bytes_before = lock_path.read_bytes()
    dirty_before = dirty_map(root)
    all_hashes_before = {rel: file_sha(root / rel) for rel in files}
    backups = {p: (root / p).read_bytes() for p in dirty_before if (root / p).is_file()}
    tracked = {os.fsdecode(n) for n in git(root, "ls-files", "-z").split(b"\0") if n}

    run_id = f"{datetime.now(IST):%Y%m%dT%H%M%S}-{uuid.uuid4().hex[:8]}"
    started = now_ist()
    env = {**os.environ, "LEGION_LANE_SCOPE": ",".join(allow)}
    try:
        proc = subprocess.run(worker_command(worker, phase_prompt), input=stdin, text=True,
                              capture_output=True, cwd=root, env=env, check=False)
        exit_code, log = proc.returncode, f"{proc.stdout}\n--- stderr ---\n{proc.stderr}"
    except FileNotFoundError as exc:
        exit_code, log = 127, f"worker CLI not found: {exc}"

    reasons: list[str] = []
    if not lock_path.is_file() or lock_path.read_bytes() != lock_bytes_before:
        lock_path.write_bytes(lock_bytes_before)
        reasons.append(f"{LOCK_NAME}: lock file tampered during worker run (restored)")

    dirty_after = dirty_map(root)
    files_after = list_files(root)
    all_hashes_after = {rel: file_sha(root / rel) for rel in files_after}
    changed = sorted(
        p
        for p in (dirty_before.keys() | dirty_after.keys() | all_hashes_before.keys() | all_hashes_after.keys())
        if p != LOCK_NAME
        and (
            dirty_before.get(p) != dirty_after.get(p)
            or all_hashes_before.get(p) != all_hashes_after.get(p)
        )
    )
    raw_after = compute_snapshot(root, kind)
    forbidden = FORBIDDEN[phase]
    to_revert: list[str] = []
    for rel in changed:
        zone = classify(rel, kind)
        if zone in forbidden:
            reasons.append(f"{rel}: forbidden {zone} zone")
        elif not matches_any(rel, effective_allow):
            reasons.append(f"{rel}: outside allowed globs")
        else:
            continue
        to_revert.append(rel)
    if raw_after.head_commit != before.head_commit:
        reasons.append("HEAD moved during the run")

    reverted = []
    for rel in to_revert:
        if err := revert(root, rel, backups, tracked):
            reasons.append(err)
        else:
            reverted.append(rel)
    final = compute_snapshot(root, kind)
    for zone in forbidden:
        if getattr(final, SHA_FIELD[zone]) != getattr(before, SHA_FIELD[zone]):
            reasons.append(f"{zone} zone still drifted after revert")
    if kind == "rightkit":
        reasons.extend(verify_rightkit_pins(root))

    receipt = WorkerRunReceipt(
        repo_kind=kind,
        run_id=run_id,
        started_at_ist=started,
        finished_at_ist=now_ist(),
        worker=worker,
        phase=phase,
        before=before,
        after=raw_after,
        allowed_globs=allow,
        changed_files=tuple(changed),
        reverted_files=tuple(reverted),
        exit_code=exit_code,
        accepted=not reasons,
        violation_reasons=tuple(reasons),
    )
    receipt_dir = Path(args.receipt_dir)
    receipt_dir.mkdir(parents=True, exist_ok=True)
    receipt_path = receipt_dir / f"{run_id}.json"
    receipt_path.write_text(receipt.model_dump_json(indent=2) + "\n")
    (receipt_dir / f"{run_id}.log").write_text(log)
    print(json.dumps({
        "repo_kind": kind, "run_id": run_id, "receipt": str(receipt_path), "accepted": receipt.accepted,
        "exit_code": exit_code, "changed_files": changed, "reverted_files": reverted,
        "violation_reasons": reasons,
    }, indent=2))
    return 0 if receipt.accepted and exit_code == 0 else 1


# ---------------------------------------------------------------- CLI

def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    p = sub.add_parser("snapshot")
    p.add_argument("--repo", default=str(REPO_ROOT))
    p.set_defaults(func=cmd_snapshot)

    p = sub.add_parser("write-lock")
    p.add_argument("--repo", default=str(REPO_ROOT))
    p.add_argument("--phase", required=True, choices=["TEST_ONLY", "PROD_FIX_ONLY"])
    p.add_argument("--out", default=LOCK_NAME)
    p.set_defaults(func=cmd_write_lock)

    p = sub.add_parser("verify-lock")
    p.add_argument("--repo", default=str(REPO_ROOT))
    p.add_argument("--lock", default=LOCK_NAME)
    p.set_defaults(func=cmd_verify_lock)

    p = sub.add_parser("run")
    p.add_argument("--repo", default=str(REPO_ROOT))
    p.add_argument("--worker", required=True, choices=["claude-haiku", "claude-sonnet", "codex", "pi-savant"])
    p.add_argument("--allow", action="append", default=[], metavar="GLOB")
    p.add_argument("--prompt-file", required=True)
    p.add_argument("--lock", default=LOCK_NAME)
    p.add_argument("--receipt-dir", default=str(DEFAULT_RECEIPT_DIR))
    p.set_defaults(func=cmd_run)
    return parser


def main() -> int:
    args = build_parser().parse_args()
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())
