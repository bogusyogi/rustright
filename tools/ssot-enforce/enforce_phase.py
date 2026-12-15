#!/usr/bin/env python3
"""Kernel-of-trust style phase enforcement for SSOT work (Python 3.12+, pydantic>=2.10).

Zones (relative to the repo root): oracle, prod (Go production), test (Go tests + testdata).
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
from contracts import PhaseLock, PhaseName, TreeSnapshot, WorkerKind, WorkerRunReceipt  # noqa: E402

IST = ZoneInfo("Asia/Kolkata")
REPO_ROOT = Path(__file__).resolve().parents[2]
LOCK_NAME = ".ssot-phase.lock.json"
DEFAULT_RECEIPT_DIR = Path("/Volumes/D/scratch/rustright-ssot-runs")

Zone = Literal["oracle", "prod", "test"]
SRC = "qualification-gate/src/"
TESTDATA = SRC + "e2e/testdata/"
ORACLE_PREFIX = "acceptance/original-source/"
ORACLE_FILES = frozenset(
    {
        "acceptance/ssot/manifest-lock.json",
        "acceptance/ssot/catalogue/requirements.json",
        "tools/ssot-enforce/contracts.py",
        "tools/ssot-enforce/enforce_phase.py",
        "tools/ssot-enforce/phase-lock.sh",
        LOCK_NAME,
    }
)

# Zone-to-field mapping on TreeSnapshot, and which zones each phase locks.
SHA_FIELD: dict[Zone, str] = {"prod": "prod_go_tree_sha", "test": "test_tree_sha", "oracle": "oracle_tree_sha"}
COUNT_FIELD: dict[Zone, str] = {"prod": "prod_file_count", "test": "test_file_count", "oracle": "oracle_file_count"}
FORBIDDEN: dict[str, tuple[Zone, ...]] = {"TEST_ONLY": ("prod", "oracle"), "PROD_FIX_ONLY": ("test", "oracle")}

# Descriptive globs recorded in the lock; classify() is authoritative (globs cannot express
# "*.go except *_test.go and testdata").
ORACLE_GLOBS = (ORACLE_PREFIX + "**", *sorted(ORACLE_FILES))
PROD_GLOBS = (SRC + "**/*.go", SRC + "go.mod", SRC + "go.sum")
TEST_GLOBS = (SRC + "**/*_test.go", TESTDATA + "**")

PROMPTS: dict[str, str] = {
    "TEST_ONLY": (
        "PHASE: TEST_ONLY. This overrides any AGENTS.md instruction to 'fix immediately'. "
        "Production Go files (non-test .go, go.mod, go.sum under qualification-gate/src/) and the "
        "oracle files are kernel-locked read-only: any edit is reverted and the run is rejected. "
        "Write or fix ONLY tests inside your allowed globs. Reproducing a bug cleanly with a "
        "failing test and a passing good control IS a success; do not attempt to fix production code."
    ),
    "PROD_FIX_ONLY": (
        "PHASE: PROD_FIX_ONLY. This overrides any instruction to weaken, skip or edit tests. "
        "Test files (*_test.go, e2e/testdata) and the oracle files are kernel-locked read-only: "
        "any edit is reverted and the run is rejected. Fix ONLY production code inside your "
        "allowed globs so the existing tests pass; never weaken tests."
    ),
}


def now_ist() -> str:
    return datetime.now(IST).strftime("%Y-%m-%d %H:%M IST")


def classify(rel: str) -> Zone | None:
    if rel.startswith(ORACLE_PREFIX) or rel in ORACLE_FILES:
        return "oracle"
    if rel.startswith(TESTDATA) or (rel.startswith(SRC) and rel.endswith("_test.go")):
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


def compute_snapshot(repo_root: Path) -> TreeSnapshot:
    """Per-zone sha256 over sorted (relpath, sha256(bytes)). The lock file itself is excluded
    from the oracle hash so a lock can embed the snapshot taken before it was written."""
    lines: dict[Zone, list[str]] = {"prod": [], "test": [], "oracle": []}
    for rel in list_files(repo_root):
        zone = classify(rel)
        if zone is not None and rel != LOCK_NAME:
            lines[zone].append(f"{rel}\0{file_sha(repo_root / rel)}\n")
    digest = {z: hashlib.sha256("".join(ls).encode()).hexdigest() for z, ls in lines.items()}
    return TreeSnapshot(
        head_commit=git(repo_root, "rev-parse", "HEAD").decode().strip(),
        prod_go_tree_sha=digest["prod"],
        test_tree_sha=digest["test"],
        oracle_tree_sha=digest["oracle"],
        prod_file_count=len(lines["prod"]),
        test_file_count=len(lines["test"]),
        oracle_file_count=len(lines["oracle"]),
    )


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
            paths.append(os.fsdecode(tokens[i]))  # rename/copy: origin follows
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

def resolve(path: str | Path) -> Path:
    p = Path(path)
    return p if p.is_absolute() else REPO_ROOT / p


def load_lock(path: Path) -> PhaseLock | None:
    return PhaseLock.model_validate_json(path.read_text()) if path.is_file() else None


def cmd_snapshot(_: argparse.Namespace) -> int:
    print(compute_snapshot(REPO_ROOT).model_dump_json(indent=2))
    return 0


def cmd_write_lock(args: argparse.Namespace) -> int:
    snap = compute_snapshot(REPO_ROOT)
    if args.phase == "TEST_ONLY":
        protected, allowed = (*PROD_GLOBS, *ORACLE_GLOBS), TEST_GLOBS
    else:
        protected, allowed = (*TEST_GLOBS, *ORACLE_GLOBS), PROD_GLOBS
    lock = PhaseLock(
        phase=args.phase,
        candidate_commit=snap.head_commit,
        locked_at_ist=now_ist(),
        snapshot=snap,
        protected_globs=protected,
        allowed_globs=allowed,
    )
    out = resolve(args.out)
    out.write_text(lock.model_dump_json(indent=2) + "\n")
    print(f"wrote {out} ({args.phase} @ {snap.head_commit[:12]})")
    return 0


def cmd_verify_lock(args: argparse.Namespace) -> int:
    path = resolve(args.lock)
    lock = load_lock(path)
    if lock is None:
        print(f"lock missing: {path}", file=sys.stderr)
        return 2
    msgs = drift(lock.phase, lock.snapshot, compute_snapshot(REPO_ROOT))
    print(json.dumps({"phase": lock.phase, "ok": not msgs, "drift": msgs}, indent=2))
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
        return ["pi", "-p", "--no-session", "--no-tools", "--model", "commandcode/subquadratic/subq-savant-1.4:free"]
    return ["codex", "exec", "--skip-git-repo-check"]


def forbidden_overlap(pattern: str, phase: PhaseName, files: list[str]) -> str | None:
    """Conservative: reject a glob matching any existing forbidden-zone file, or whose
    wildcard-expanded sample path would land in a forbidden zone."""
    if pattern.startswith("/") or ".." in Path(pattern).parts:
        return "must be a repo-relative glob without '..'"
    forbidden = FORBIDDEN[phase]
    rx = glob_re(pattern)
    for rel in files:
        if classify(rel) in forbidden and rx.match(rel):
            return f"matches {classify(rel)} file {rel}"
    sample = re.sub(r"[*?]+", "x", pattern.replace("**/", "x/"))
    if classify(sample) in forbidden:
        return f"could create {classify(sample)} file such as {sample}"
    return None


def revert(root: Path, rel: str, backups: dict[str, bytes], tracked: set[str]) -> str | None:
    """Restore `rel` to its pre-run state; return an error string on failure."""
    path = root / rel
    try:
        if rel in backups:  # was dirty before the run: restore the exact pre-run bytes
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(backups[rel])
        elif rel in tracked:
            git(root, "checkout", "HEAD", "--", rel)
        else:  # newly created, untracked before the run
            subprocess.run(["git", "-C", str(root), "rm", "-q", "--cached", "--ignore-unmatch", "--", rel],
                           capture_output=True, check=False)
            path.unlink(missing_ok=True)
    except (OSError, subprocess.CalledProcessError) as exc:
        return f"{rel}: revert failed: {exc}"
    return None


def cmd_run(args: argparse.Namespace) -> int:
    root = REPO_ROOT
    lock = load_lock(resolve(args.lock))
    if lock is None:
        print(f"lock missing: {resolve(args.lock)}", file=sys.stderr)
        return 2
    before = compute_snapshot(root)
    if msgs := drift(lock.phase, lock.snapshot, before):
        print("lock already violated:\n  " + "\n  ".join(msgs), file=sys.stderr)
        return 2

    phase, worker = lock.phase, args.worker
    allow = tuple(args.allow)
    if not allow and worker != "pi-savant":
        print("at least one --allow GLOB is required", file=sys.stderr)
        return 2
    files = list_files(root)
    for glob in allow:
        if reason := forbidden_overlap(glob, phase, files):
            print(f"--allow {glob!r} rejected: {reason}", file=sys.stderr)
            return 2
    effective_allow = () if worker == "pi-savant" else allow  # read-only audit: 0 changes

    prompt_file = Path(args.prompt_file)
    if not prompt_file.is_file():
        print(f"prompt file missing: {prompt_file}", file=sys.stderr)
        return 2
    user_prompt = prompt_file.read_text()
    phase_prompt = PROMPTS[phase]
    stdin = user_prompt if worker.startswith("claude") else f"{phase_prompt}\n\n{user_prompt}"

    dirty_before = dirty_map(root)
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

    # Detect before reverting so violations are visible in the receipt.
    dirty_after = dirty_map(root)
    changed = sorted(p for p in dirty_before.keys() | dirty_after.keys()
                     if dirty_before.get(p) != dirty_after.get(p))
    raw_after = compute_snapshot(root)
    forbidden = FORBIDDEN[phase]
    reasons: list[str] = []
    to_revert: list[str] = []
    for rel in changed:
        zone = classify(rel)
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
    final = compute_snapshot(root)
    for zone in forbidden:
        if getattr(final, SHA_FIELD[zone]) != getattr(before, SHA_FIELD[zone]):
            reasons.append(f"{zone} zone still drifted after revert")

    receipt = WorkerRunReceipt(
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
        "run_id": run_id, "receipt": str(receipt_path), "accepted": receipt.accepted,
        "exit_code": exit_code, "changed_files": changed, "reverted_files": reverted,
        "violation_reasons": reasons,
    }, indent=2))
    return 0 if receipt.accepted and exit_code == 0 else 1


# ---------------------------------------------------------------- CLI

def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("snapshot").set_defaults(func=cmd_snapshot)

    p = sub.add_parser("write-lock")
    p.add_argument("--phase", required=True, choices=["TEST_ONLY", "PROD_FIX_ONLY"])
    p.add_argument("--out", default=LOCK_NAME)
    p.set_defaults(func=cmd_write_lock)

    p = sub.add_parser("verify-lock")
    p.add_argument("--lock", default=LOCK_NAME)
    p.set_defaults(func=cmd_verify_lock)

    p = sub.add_parser("run")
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
