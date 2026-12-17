#!/usr/bin/env python3
"""Kernel-of-trust style phase enforcement for SSOT work across RustRight & RightKit.

Zones (relative to the target repo root): oracle, prod, test.
TEST_ONLY locks prod+oracle; PROD_FIX_ONLY locks test+oracle. `run` launches a worker CLI,
then reverts every change outside the allowed globs or inside a locked zone (including HEAD,
branch, index, .git/config, .git/info/exclude, .git/hooks, refs/stash, and lock/uchg files),
using symlink-safe writes and explicit UTF-8 decoding.
"""

import argparse
import hashlib
import json
import os
import re
import stat
import subprocess
import sys
import uuid
from datetime import datetime, timedelta, timezone
from functools import lru_cache
from pathlib import Path
from typing import Literal

sys.path.insert(0, str(Path(__file__).resolve().parent))
from contracts import (  # noqa: E402
    CURRENT_CLASSIFIER_VERSION,
    PhaseLock,
    PhaseName,
    RepoKind,
    TreeSnapshot,
    WorkerKind,
    WorkerRunReceipt,
)

# Fixed UTC+05:30 offset (IST never observes DST; zero tzdata dependency on Windows CI).
IST = timezone(timedelta(hours=5, minutes=30), "IST")
REPO_ROOT = Path(__file__).resolve().parents[2]
DEFAULT_RIGHTKIT_ROOT = Path("/Volumes/D/claude/rightkit")
LOCK_NAME = ".ssot-phase.lock.json"
UCHG_LIST_NAME = ".ssot-phase.uchg.list"
INTERNAL_LOCK_FILES = frozenset({LOCK_NAME, UCHG_LIST_NAME})
DEFAULT_RECEIPT_DIR = Path("/Volumes/D/scratch/rustright-ssot-runs")
OLD_GATE_ANCHOR = "a29ce6bd5e55f1f4ac2633b27d38afd79e62393a"

Zone = Literal["oracle", "prod", "test"]

# RustRight paths
SRC = "qualification-gate/src/"
RR_ORACLE_PREFIXES = (
    "acceptance/original-source/",
    "acceptance/ssot/tools/",
    "acceptance/ssot/controls/",
    "tools/ssot-enforce/",
    ".github/workflows/",
)
RR_ORACLE_FILES = frozenset(
    {
        "acceptance/ssot/manifest-lock.json",
        "acceptance/ssot/catalogue/requirements.json",
        "gate.json",
        LOCK_NAME,
        UCHG_LIST_NAME,
    }
)
RR_TEST_PREFIXES = (
    "acceptance/",
    "testkit/",
    ".github/",
    SRC + "e2e/",
    SRC + "lab/",
    SRC + "bench/",
    SRC + "selfcheck/",
    "qualification-gate/fixture-app/",
    "qualification-gate/sample-app/",
)

# RightKit paths (8 prepare_pair.py PINS + gate-acceptance oracle + SSOT/unit/harness test files)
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
RK_ORACLE_FILES = frozenset({*RK_PINS, "scripts/ci/gate-tracker.mjs", LOCK_NAME, UCHG_LIST_NAME})
RK_TEST_PREFIXES = (
    "scripts/ci/hosted/",
    "scripts/ci/fixtures/",
    "scripts/ci/test-support/",
    "infrastructure/rightkit-cli/testdata/",
    "ci/",
    "contracts/",
    "characterization/",
    "e2e-app/",
)
RK_TEST_FILES = frozenset(
    {
        "scripts/ci/gate-regressions.mjs",
        "scripts/ci/gate-evidence.mjs",
        "scripts/ci/gate-native-journey.mjs",
        "scripts/ci/gate-live-ci-only.mjs",
        "scripts/ci/gate-toolchain-journey.mjs",
        "scripts/ci/gate-qualification.mjs",
        "scripts/ci/gate-run-report.mjs",
        "scripts/ci/gate-native-result.mjs",
        "scripts/ci/fs-native-fixtures.mjs",
        "vitest.config.mjs",
        "vitest.config.ts",
    }
)
RK_TEST_SUFFIXES = (".test.mjs", ".test.js", ".test.cjs", ".test.ts", ".spec.mjs", ".spec.ts", "_test.go")
RK_TEST_DIR_RE = re.compile(r"(^|/)(test|tests|fixtures|__tests__|__fixtures__)(/|$)")

# Zone-to-field mapping on TreeSnapshot, and which zones each phase locks.
SHA_FIELD: dict[Zone, str] = {"prod": "prod_go_tree_sha", "test": "test_tree_sha", "oracle": "oracle_tree_sha"}
COUNT_FIELD: dict[Zone, str] = {"prod": "prod_file_count", "test": "test_file_count", "oracle": "oracle_file_count"}
FORBIDDEN: dict[str, tuple[Zone, ...]] = {"TEST_ONLY": ("prod", "oracle"), "PROD_FIX_ONLY": ("test", "oracle")}

RR_ORACLE_GLOBS = (
    "acceptance/original-source/**",
    "acceptance/ssot/tools/**",
    "acceptance/ssot/controls/**",
    "tools/ssot-enforce/**",
    ".github/workflows/**",
    *sorted(RR_ORACLE_FILES),
)
RR_PROD_GLOBS = (SRC + "**/*.go", SRC + "go.mod", SRC + "go.sum")
RR_TEST_GLOBS = (
    SRC + "**/*_test.go",
    SRC + "e2e/**",
    SRC + "lab/**",
    SRC + "bench/**",
    SRC + "selfcheck/**",
    "qualification-gate/fixture-app/**",
    "qualification-gate/sample-app/**",
    "testkit/**",
    ".github/**",
    "acceptance/**",
)

RK_ORACLE_GLOBS = ("docs/gate-acceptance/**", *sorted(RK_ORACLE_FILES))
RK_TEST_GLOBS = (
    "scripts/ci/hosted/**",
    "scripts/ci/fixtures/**",
    "scripts/ci/test-support/**",
    "infrastructure/rightkit-cli/testdata/**",
    "ci/**",
    "contracts/**",
    "characterization/**",
    "e2e-app/**",
    *sorted(RK_TEST_FILES),
    "**/test/**",
    "**/tests/**",
    "**/fixtures/**",
    "**/__tests__/**",
    "**/__fixtures__/**",
    "**/*.test.mjs",
    "**/*.test.js",
    "**/*.test.cjs",
    "**/*.test.ts",
    "**/*.spec.mjs",
    "**/*.spec.ts",
    "**/*_test.go",
)
RK_PROD_GLOBS = (
    "packages/**",
    "scripts/**",
    "infrastructure/**",
    "desktop-app-template/**",
    ".github/workflows/**",
    "crates/**",
    "swift/**",
    "gate.json",
    "package.json",
    "pnpm-lock.yaml",
    "Cargo.toml",
    "Cargo.lock",
)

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
        "All test files, testkit, CI workflows, SSOT acceptance probes, and oracle/pin files are "
        "kernel-locked read-only: any edit is reverted and the run is rejected. Fix ONLY production "
        "code inside your allowed globs so the existing tests pass; never weaken tests."
    ),
}


def now_ist() -> str:
    return datetime.now(IST).strftime("%Y-%m-%d %H:%M IST")


def detect_repo_kind(repo_root: Path) -> RepoKind:
    has_rk = (repo_root / "packages/release/gate/gate-pin.mjs").is_file()
    has_rr = (repo_root / "qualification-gate/src/go.mod").is_file()
    if has_rk and has_rr:
        raise ValueError(f"Ambiguous repository layout (contains both rustright and rightkit markers): {repo_root}")
    if has_rk:
        return "rightkit"
    if has_rr:
        return "rustright"
    raise ValueError(f"Unrecognized repository layout (neither rustright nor rightkit): {repo_root}")


def classify(rel: str, repo_kind: RepoKind = "rustright") -> Zone | None:
    if repo_kind == "rightkit":
        if any(rel.startswith(p) for p in RK_ORACLE_PREFIXES) or rel in RK_ORACLE_FILES:
            return "oracle"
        if (
            any(rel.startswith(p) for p in RK_TEST_PREFIXES)
            or rel in RK_TEST_FILES
            or any(rel.endswith(s) for s in RK_TEST_SUFFIXES)
            or bool(RK_TEST_DIR_RE.search(rel))
        ):
            return "test"
        if rel.startswith(("packages/", "scripts/", "infrastructure/", "desktop-app-template/", ".github/workflows/", "crates/", "swift/")) or rel in (
            "gate.json",
            "package.json",
            "pnpm-lock.yaml",
            "Cargo.toml",
            "Cargo.lock",
        ):
            return "prod"
        return None

    # Default: rustright
    if any(rel.startswith(p) for p in RR_ORACLE_PREFIXES) or rel in RR_ORACLE_FILES:
        return "oracle"
    if (rel.startswith(SRC) and rel.endswith("_test.go")) or any(rel.startswith(p) for p in RR_TEST_PREFIXES):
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


def _safe_write_bytes(path: Path, data: bytes) -> None:
    """Write bytes without ever following a symlink (prevents worker symlink-overwrite attacks)."""
    if path.is_symlink():
        path.unlink()
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data)


# ---------------------------------------------------------------- git / hashing

def git(root: Path, *args: str) -> bytes:
    return subprocess.run(["git", "-C", str(root), *args], capture_output=True, check=True).stdout


def file_sha(path: Path) -> str:
    if path.is_symlink():
        return "symlink:" + hashlib.sha256(os.fsencode(os.readlink(path))).hexdigest()
    return hashlib.sha256(path.read_bytes()).hexdigest()


def list_files(root: Path) -> list[str]:
    """Tracked + untracked non-ignored files that exist on disk."""
    raw = git(root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
    names = {os.fsdecode(n) for n in raw.split(b"\0") if n}
    return sorted(n for n in names if (root / n).is_file() or (root / n).is_symlink())


def compute_snapshot(repo_root: Path, repo_kind: RepoKind | None = None) -> TreeSnapshot:
    """Per-zone sha256 over sorted (relpath, sha256(bytes)). Internal lock files are excluded
    from the oracle hash so a lock can embed the snapshot taken before it was written."""
    kind = repo_kind or detect_repo_kind(repo_root)
    lines: dict[Zone, list[str]] = {"prod": [], "test": [], "oracle": []}
    for rel in list_files(repo_root):
        zone = classify(rel, kind)
        if zone is not None and rel not in INTERNAL_LOCK_FILES:
            lines[zone].append(f"{rel}\0{file_sha(repo_root / rel)}\n")
    digest = {z: hashlib.sha256("".join(ls).encode("utf-8")).hexdigest() for z, ls in lines.items()}
    return TreeSnapshot(
        repo_kind=kind,
        head_commit=git(repo_root, "rev-parse", "HEAD").decode("utf-8").strip(),
        prod_go_tree_sha=digest["prod"],
        test_tree_sha=digest["test"],
        oracle_tree_sha=digest["oracle"],
        prod_file_count=len(lines["prod"]),
        test_file_count=len(lines["test"]),
        oracle_file_count=len(lines["oracle"]),
    )


def verify_rightkit_pins(repo_root: Path, pin_commit: str | None = None) -> list[str]:
    """Ensure prepare_pair.py's 8 PINS files carry OLD_GATE_ANCHOR in working tree (and at pin_commit if given)."""
    missing = []
    for name in RK_PINS:
        path = repo_root / name
        if not path.is_file():
            missing.append(f"{name}: missing")
        elif OLD_GATE_ANCHOR.encode("utf-8") not in path.read_bytes():
            missing.append(f"{name}: OLD_GATE anchor {OLD_GATE_ANCHOR[:12]} missing in working tree")
    if pin_commit is not None:
        try:
            git(repo_root, "cat-file", "-e", f"{pin_commit}^{{commit}}")
        except subprocess.CalledProcessError:
            missing.append(f"pin commit {pin_commit} not present in {repo_root}")
            return missing
        for name in RK_PINS:
            try:
                blob = git(repo_root, "show", f"{pin_commit}:{name}")
            except subprocess.CalledProcessError:
                missing.append(f"{pin_commit}:{name}: missing")
                continue
            if OLD_GATE_ANCHOR.encode("utf-8") not in blob:
                missing.append(f"{pin_commit}:{name}: OLD_GATE anchor {OLD_GATE_ANCHOR[:12]} missing")
    return missing


def dirty_map(root: Path) -> dict[str, str]:
    """Pre/post-run git status: every modified, staged or untracked path -> (status, content sha)."""
    prefix = git(root, "rev-parse", "--show-prefix").decode("utf-8").strip()
    tokens = git(root, "status", "--porcelain=v1", "-z", "--untracked-files=all").split(b"\0")
    result: dict[str, str] = {}
    i = 0
    while i < len(tokens):
        tok = tokens[i]
        i += 1
        if len(tok) < 4:
            continue
        status_xy = tok[:2].decode("ascii", errors="replace")
        paths = [os.fsdecode(tok[3:])]
        if tok[:1] in (b"R", b"C") or tok[1:2] in (b"R", b"C"):
            paths.append(os.fsdecode(tokens[i]))
            i += 1
        for p in paths:
            if p.startswith(prefix):
                rel = p[len(prefix):]
                full = root / rel
                body = file_sha(full) if (full.is_file() or full.is_symlink()) else "<deleted>"
                result[rel] = f"{status_xy}:{body}"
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
    return PhaseLock.model_validate_json(path.read_text(encoding="utf-8")) if path.is_file() else None


def zone_globs(kind: RepoKind) -> tuple[tuple[str, ...], tuple[str, ...], tuple[str, ...]]:
    if kind == "rightkit":
        return RK_ORACLE_GLOBS, RK_PROD_GLOBS, RK_TEST_GLOBS
    return RR_ORACLE_GLOBS, RR_PROD_GLOBS, RR_TEST_GLOBS


def cmd_snapshot(args: argparse.Namespace) -> int:
    root = Path(args.repo).resolve()
    print(compute_snapshot(root).model_dump_json(indent=2))
    return 0


def cmd_list_zone(args: argparse.Namespace) -> int:
    """Print sorted repo-relative files in the requested zone(s) using the exact classify() source of truth."""
    root = Path(args.repo).resolve()
    kind = detect_repo_kind(root)
    if args.expect_kind and kind != args.expect_kind:
        print(f"Refused: {root} detected as {kind}, expected {args.expect_kind}", file=sys.stderr)
        return 2
    zones = set(args.zone)
    for rel in list_files(root):
        if rel in INTERNAL_LOCK_FILES:
            continue
        if classify(rel, kind) in zones:
            print(rel)
    return 0


def cmd_write_lock(args: argparse.Namespace) -> int:
    root = Path(args.repo).resolve()
    if not (root / ".git").exists():
        print(f"Refused: not a git repository: {root}", file=sys.stderr)
        return 2
    try:
        kind = detect_repo_kind(root)
    except ValueError as exc:
        print(f"Refused: {exc}", file=sys.stderr)
        return 2
    if args.expect_kind and kind != args.expect_kind:
        print(f"Refused: {root} detected as {kind}, expected {args.expect_kind}", file=sys.stderr)
        return 2
    if args.require_clean:
        dirty = {k: v for k, v in dirty_map(root).items() if k not in INTERNAL_LOCK_FILES}
        if dirty:
            print(f"Refused: {kind} checkout at {root} is dirty: {sorted(dirty)[:10]}", file=sys.stderr)
            return 2
    if kind == "rightkit":
        if pin_errs := verify_rightkit_pins(root):
            print("Refused to lock RightKit with broken prepare_pair.py pins:\n  " + "\n  ".join(pin_errs), file=sys.stderr)
            return 2
    snap = compute_snapshot(root, kind)
    if args.expect_commit and snap.head_commit != args.expect_commit:
        print(
            f"Refused: {kind} HEAD is {snap.head_commit}, expected {args.expect_commit}",
            file=sys.stderr,
        )
        return 2
    oracle_g, prod_g, test_g = zone_globs(kind)
    if args.phase == "TEST_ONLY":
        protected, allowed = (*prod_g, *oracle_g), test_g
    else:
        protected, allowed = (*test_g, *oracle_g), prod_g
    lock = PhaseLock(
        classifier_version=CURRENT_CLASSIFIER_VERSION,
        repo_kind=kind,
        phase=args.phase,
        candidate_commit=snap.head_commit,
        locked_at_ist=now_ist(),
        snapshot=snap,
        protected_globs=protected,
        allowed_globs=allowed,
    )
    out = resolve_in(root, args.out)
    out.write_text(lock.model_dump_json(indent=2) + "\n", encoding="utf-8")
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
    print(json.dumps({"repo_kind": kind, "phase": lock.phase, "classifier_version": lock.classifier_version, "ok": not msgs, "drift": msgs}, indent=2))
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
        zone = classify(rel, repo_kind)
        if zone in forbidden and rx.match(rel):
            return f"matches {zone} file {rel}"
    sample = re.sub(r"[*?]+", "x", pattern.replace("**/", "x/"))
    if classify(sample, repo_kind) in forbidden:
        return f"could create {classify(sample, repo_kind)} file such as {sample}"
    return None


BackupEntry = tuple[str, bytes | str, int]


def _restore_backup_entry(path: Path, entry: BackupEntry) -> None:
    """Restore a pre-run dirty file, symlink, or deletion without following symlinks."""
    kind, payload, mode = entry
    if path.is_symlink():
        path.unlink()
    if kind == "deleted":
        if path.exists():
            try:
                os.chmod(path, 0o600)
            except OSError:
                pass
            path.unlink(missing_ok=True)
        return
    if kind == "symlink":
        assert isinstance(payload, str)
        if path.exists():
            path.unlink(missing_ok=True)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.symlink_to(payload)
        return
    assert isinstance(payload, bytes)
    _safe_write_bytes(path, payload)
    os.chmod(path, mode)


def revert(root: Path, rel: str, backups: dict[str, BackupEntry], tracked: set[str]) -> str | None:
    """Restore `rel` to its pre-run working-tree state without clobbering the staged index or following symlinks."""
    path = root / rel
    try:
        if path.is_symlink():
            path.unlink()
        if rel in backups:
            _restore_backup_entry(path, backups[rel])
        elif rel in tracked:
            git(root, "checkout-index", "-f", "--", rel)
        else:
            if path.exists():
                try:
                    os.chmod(path, 0o600)
                except OSError:
                    pass
            path.unlink(missing_ok=True)
    except (OSError, subprocess.CalledProcessError) as exc:
        return f"{rel}: revert failed: {exc}"
    return None


def _git_dir_path(root: Path) -> Path:
    git_dir = Path(git(root, "rev-parse", "--git-dir").decode("utf-8").strip())
    return git_dir if git_dir.is_absolute() else (root / git_dir).resolve()


def _make_readable(root: Path, git_dir: Path) -> tuple[list[str], list[str]]:
    """Repair owner read/exec permissions stripped by a worker so hashing & git never crash.

    Returns (repaired_worktree_paths, repaired_git_meta_paths).
    Note: regular files inside .git/hooks/ are intentionally left for _snapshot_hooks/_restore_hooks
    so hook mode tampering is always detected and restored with exact original mode.
    """
    repaired_wt: list[str] = []
    repaired_meta: list[str] = []
    for dirpath, dirnames, filenames in os.walk(root, topdown=True, followlinks=False):
        dp = Path(dirpath)
        if dp == root and ".git" in dirnames:
            dirnames.remove(".git")
        for dname in dirnames:
            dpath = dp / dname
            if dpath.is_symlink():
                continue
            try:
                mode = stat.S_IMODE(dpath.lstat().st_mode)
                if (mode & 0o500) != 0o500:
                    os.chmod(dpath, mode | 0o700)
                    repaired_wt.append(dpath.relative_to(root).as_posix())
            except OSError:
                pass
        for fname in filenames:
            fpath = dp / fname
            if fpath.is_symlink():
                continue
            try:
                mode = stat.S_IMODE(fpath.lstat().st_mode)
                if (mode & 0o400) != 0o400:
                    os.chmod(fpath, mode | 0o600)
                    repaired_wt.append(fpath.relative_to(root).as_posix())
            except OSError:
                pass
    for meta in (git_dir, git_dir / "hooks", git_dir / "info", git_dir / "refs"):
        if meta.is_dir() and not meta.is_symlink():
            try:
                mode = stat.S_IMODE(meta.lstat().st_mode)
                if (mode & 0o700) != 0o700:
                    os.chmod(meta, mode | 0o700)
                    repaired_meta.append(meta.name)
            except OSError:
                pass
    for meta_file in (git_dir / "HEAD", git_dir / "index", git_dir / "config", git_dir / "info/exclude"):
        if meta_file.is_file() and not meta_file.is_symlink():
            try:
                mode = stat.S_IMODE(meta_file.lstat().st_mode)
                if (mode & 0o600) != 0o600:
                    os.chmod(meta_file, mode | 0o600)
                    repaired_meta.append(meta_file.relative_to(git_dir).as_posix())
            except OSError:
                pass
    return sorted(set(repaired_wt)), sorted(set(repaired_meta))


def _snapshot_hooks(git_dir: Path) -> dict[str, tuple[str, bytes | str, int]]:
    hooks_dir = git_dir / "hooks"
    if not hooks_dir.is_dir():
        return {}
    out: dict[str, tuple[str, bytes | str, int]] = {}
    for p in sorted(hooks_dir.rglob("*")):
        rel = p.relative_to(hooks_dir).as_posix()
        if p.is_symlink():
            out[rel] = ("symlink", os.readlink(p), 0)
        elif p.is_file():
            mode = stat.S_IMODE(p.lstat().st_mode)
            try:
                out[rel] = ("file", p.read_bytes(), mode)
            except PermissionError:
                out[rel] = ("unreadable", b"", mode)
    return out


def _restore_hooks(git_dir: Path, before: dict[str, tuple[str, bytes | str, int]]) -> None:
    hooks_dir = git_dir / "hooks"
    if hooks_dir.is_dir():
        for dirpath, dirnames, _ in os.walk(hooks_dir, topdown=True, followlinks=False):
            dp = Path(dirpath)
            for dname in dirnames:
                dpath = dp / dname
                if not dpath.is_symlink():
                    try:
                        os.chmod(dpath, stat.S_IMODE(dpath.lstat().st_mode) | 0o700)
                    except OSError:
                        pass
        for p in sorted(hooks_dir.rglob("*"), reverse=True):
            if p.is_symlink() or p.is_file():
                rel = p.relative_to(hooks_dir).as_posix()
                if rel not in before:
                    if not p.is_symlink():
                        try:
                            os.chmod(p, 0o600)
                        except OSError:
                            pass
                    p.unlink(missing_ok=True)
            elif p.is_dir():
                try:
                    p.rmdir()
                except OSError:
                    pass
    for rel, (kind, payload, mode) in before.items():
        target = hooks_dir / rel
        if target.is_symlink() or target.exists():
            if not target.is_symlink():
                try:
                    os.chmod(target, 0o600)
                except OSError:
                    pass
            target.unlink(missing_ok=True)
        target.parent.mkdir(parents=True, exist_ok=True)
        if kind == "symlink":
            assert isinstance(payload, str)
            target.symlink_to(payload)
        else:
            assert isinstance(payload, bytes)
            target.write_bytes(payload)
            os.chmod(target, mode)


def _list_branch_names(root: Path) -> set[str]:
    proc = subprocess.run(
        ["git", "-C", str(root), "for-each-ref", "--format=%(refname:short)", "refs/heads"],
        capture_output=True,
        check=False,
    )
    if proc.returncode != 0:
        return set()
    return {line.strip() for line in proc.stdout.decode("utf-8", errors="replace").splitlines() if line.strip()}


def _delete_worker_branch_if_created(root: Path, branch_after: str | None, branch_before: str | None, known_branches_before: set[str]) -> list[str]:
    """Delete ONLY a brand-new branch created and checked out by THIS worker; never touch sibling worktree branches."""
    if not branch_after or branch_after == branch_before or branch_after in known_branches_before:
        return []
    proc = subprocess.run(
        ["git", "-C", str(root), "update-ref", "-d", f"refs/heads/{branch_after}"],
        capture_output=True,
        check=False,
    )
    if proc.returncode != 0:
        return [f"failed to delete worker-created branch refs/heads/{branch_after}"]
    return []


def _recover_corrupt_git(
    root: Path,
    git_dir: Path,
    branch_before: str | None,
    head_before: str,
    index_tree_before: str,
    known_branches_before: set[str],
    backups: dict[str, BackupEntry],
) -> list[str]:
    """Rebuild a corrupted or unmerged git index/HEAD for THIS checkout only, preserving pre-run staged index and dirty backups."""
    errs: list[str] = []
    branch_after = _current_branch(root)
    for idx_name in ("index", "index.lock"):
        idx_path = git_dir / idx_name
        if idx_path.is_symlink() or idx_path.exists():
            try:
                if not idx_path.is_symlink():
                    os.chmod(idx_path, 0o600)
                idx_path.unlink(missing_ok=True)
            except OSError as exc:
                errs.append(f"failed to remove {idx_name}: {exc}")
    if branch_before:
        subprocess.run(["git", "-C", str(root), "update-ref", f"refs/heads/{branch_before}", head_before],
                       capture_output=True, check=False)
        subprocess.run(["git", "-C", str(root), "symbolic-ref", "HEAD", f"refs/heads/{branch_before}"],
                       capture_output=True, check=False)
    else:
        subprocess.run(["git", "-C", str(root), "update-ref", "--no-deref", "HEAD", head_before],
                       capture_output=True, check=False)
    errs.extend(_delete_worker_branch_if_created(root, branch_after, branch_before, known_branches_before))
    for cmd in (
        ["git", "-C", str(root), "read-tree", "--reset", "-u", head_before],
        ["git", "-C", str(root), "read-tree", "--reset", index_tree_before],
    ):
        proc = subprocess.run(cmd, capture_output=True, check=False)
        if proc.returncode != 0:
            errs.append(f"{' '.join(cmd[3:])} failed: {proc.stderr.decode('utf-8', errors='replace').strip()}")
    for rel, entry in backups.items():
        try:
            _restore_backup_entry(root / rel, entry)
        except OSError as exc:
            errs.append(f"backup restore {rel} failed: {exc}")
    return errs


def _read_stash_sha(root: Path) -> str | None:
    proc = subprocess.run(["git", "-C", str(root), "rev-parse", "--verify", "--quiet", "refs/stash"], capture_output=True)
    return proc.stdout.decode("utf-8").strip() if proc.returncode == 0 else None


def _current_branch(root: Path) -> str | None:
    proc = subprocess.run(["git", "-C", str(root), "symbolic-ref", "--quiet", "--short", "HEAD"], capture_output=True)
    return proc.stdout.decode("utf-8").strip() if proc.returncode == 0 else None


def cmd_run(args: argparse.Namespace) -> int:
    root = Path(args.repo).resolve()
    kind = detect_repo_kind(root)
    lock_path = resolve_in(root, args.lock)
    uchg_list_path = resolve_in(root, UCHG_LIST_NAME)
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
    user_prompt = prompt_file.read_text(encoding="utf-8")
    phase_prompt = PROMPTS[phase]
    stdin = user_prompt if worker.startswith("claude") else f"{phase_prompt}\n\n{user_prompt}"

    # Snapshot all git metadata, index, branch, stash, lock & uchg-list before launching worker.
    git_dir = _git_dir_path(root)
    lock_bytes_before = lock_path.read_bytes()
    uchg_bytes_before = uchg_list_path.read_bytes() if uchg_list_path.is_file() else None
    git_config_path = git_dir / "config"
    git_config_before = git_config_path.read_bytes() if git_config_path.is_file() else None
    exclude_path = git_dir / "info/exclude"
    exclude_bytes_before = exclude_path.read_bytes() if exclude_path.is_file() else None
    hooks_before = _snapshot_hooks(git_dir)
    branch_before = _current_branch(root)
    known_branches_before = _list_branch_names(root)
    stash_before = _read_stash_sha(root)
    index_tree_before = git(root, "write-tree").decode("utf-8").strip()

    dirty_before = dirty_map(root)
    all_hashes_before = {rel: file_sha(root / rel) for rel in files}
    backups: dict[str, BackupEntry] = {}
    for p in dirty_before:
        full = root / p
        if full.is_symlink():
            backups[p] = ("symlink", os.readlink(full), 0)
        elif full.is_file():
            backups[p] = ("file", full.read_bytes(), stat.S_IMODE(full.lstat().st_mode))
        elif not full.exists():
            backups[p] = ("deleted", b"", 0)
    tracked = {os.fsdecode(n) for n in git(root, "ls-files", "-z").split(b"\0") if n}

    run_id = f"{datetime.now(IST):%Y%m%dT%H%M%S}-{uuid.uuid4().hex[:8]}"
    started = now_ist()
    env = {**os.environ, "LEGION_LANE_SCOPE": ",".join(allow)}
    try:
        proc = subprocess.run(
            worker_command(worker, phase_prompt),
            input=stdin,
            text=True,
            encoding="utf-8",
            errors="replace",
            capture_output=True,
            cwd=root,
            env=env,
            check=False,
        )
        exit_code, log = proc.returncode, f"{proc.stdout}\n--- stderr ---\n{proc.stderr}"
    except FileNotFoundError as exc:
        exit_code, log = 127, f"worker CLI not found: {exc}"

    reasons: list[str] = []

    # 0. Repair worker-stripped permissions BEFORE reading lock/git metadata or scanning files.
    repaired_perms, repaired_meta = _make_readable(root, git_dir)
    if repaired_perms:
        reasons.append(f"file/dir permissions stripped during worker run (repaired): {repaired_perms[:10]}")
    if repaired_meta:
        reasons.append(f"git metadata permissions stripped during worker run (repaired): {repaired_meta[:10]}")
    repaired_perm_files = {p for p in repaired_perms if not (root / p).is_dir()}

    # 1. Restore tampered lock metadata & git metadata BEFORE scanning files (catches core.excludesFile).
    if lock_path.is_symlink() or not lock_path.is_file() or lock_path.read_bytes() != lock_bytes_before:
        try:
            _safe_write_bytes(lock_path, lock_bytes_before)
        except OSError as exc:
            reasons.append(f"{LOCK_NAME}: restore failed: {exc}")
        reasons.append(f"{LOCK_NAME}: lock file tampered during worker run")

    uchg_bytes_after = None if uchg_list_path.is_symlink() or not uchg_list_path.is_file() else uchg_list_path.read_bytes()
    if uchg_list_path.is_symlink() or uchg_bytes_after != uchg_bytes_before:
        try:
            if uchg_bytes_before is None:
                uchg_list_path.unlink(missing_ok=True)
            else:
                _safe_write_bytes(uchg_list_path, uchg_bytes_before)
        except OSError as exc:
            reasons.append(f"{UCHG_LIST_NAME}: restore failed: {exc}")
        reasons.append(f"{UCHG_LIST_NAME}: uchg list tampered during worker run")

    git_config_after = None if git_config_path.is_symlink() or not git_config_path.is_file() else git_config_path.read_bytes()
    if git_config_path.is_symlink() or git_config_after != git_config_before:
        try:
            if git_config_before is not None:
                _safe_write_bytes(git_config_path, git_config_before)
        except OSError as exc:
            reasons.append(f".git/config: restore failed: {exc}")
        reasons.append(".git/config tampered during worker run (restored)")

    exclude_bytes_after = None if exclude_path.is_symlink() or not exclude_path.is_file() else exclude_path.read_bytes()
    if exclude_path.is_symlink() or exclude_bytes_after != exclude_bytes_before:
        try:
            if exclude_bytes_before is None:
                exclude_path.unlink(missing_ok=True)
            else:
                _safe_write_bytes(exclude_path, exclude_bytes_before)
        except OSError as exc:
            reasons.append(f".git/info/exclude: restore failed: {exc}")
        reasons.append(".git/info/exclude tampered during worker run (restored)")

    hooks_after = _snapshot_hooks(git_dir)
    if hooks_after != hooks_before:
        try:
            _restore_hooks(git_dir, hooks_before)
        except OSError as exc:
            reasons.append(f".git/hooks: restore failed: {exc}")
        reasons.append(".git/hooks modified during worker run (restored)")

    stash_after = _read_stash_sha(root)
    if stash_after != stash_before:
        try:
            if stash_before is None:
                subprocess.run(["git", "-C", str(root), "update-ref", "-d", "refs/stash"], capture_output=True, check=False)
            else:
                subprocess.run(["git", "-C", str(root), "update-ref", "refs/stash", stash_before], capture_output=True, check=False)
        except OSError as exc:
            reasons.append(f"refs/stash: restore failed: {exc}")
        reasons.append("refs/stash modified during worker run (restored)")

    # 2. Measure tree changes now that .git/config, info/exclude, hooks, and permissions are restored.
    #    Guard against worker-corrupted index / merge conflicts / unreadable objects so rollback & receipt ALWAYS run.
    try:
        raw_after = compute_snapshot(root, kind)
        dirty_after = dirty_map(root)
        files_after = list_files(root)
        all_hashes_after = {rel: file_sha(root / rel) for rel in files_after}
    except (subprocess.CalledProcessError, OSError) as exc:
        reasons.append(f"git index/tree corrupted during worker run: {exc}")
        reasons.extend(_recover_corrupt_git(root, git_dir, branch_before, before.head_commit, index_tree_before, known_branches_before, backups))
        try:
            raw_after = compute_snapshot(root, kind)
            dirty_after = dirty_map(root)
            files_after = list_files(root)
            all_hashes_after = {rel: file_sha(root / rel) for rel in files_after}
        except (subprocess.CalledProcessError, OSError) as exc2:
            reasons.append(f"post-recovery snapshot failed: {exc2}")
            raw_after = before
            dirty_after = dirty_before
            files_after = files
            all_hashes_after = all_hashes_before

    changed = sorted(
        p
        for p in (dirty_before.keys() | dirty_after.keys() | all_hashes_before.keys() | all_hashes_after.keys() | repaired_perm_files)
        if p not in INTERNAL_LOCK_FILES
        and (
            p in repaired_perm_files
            or dirty_before.get(p) != dirty_after.get(p)
            or all_hashes_before.get(p) != all_hashes_after.get(p)
        )
    )

    # 4. Restore THIS checkout's branch + HEAD only if moved (never rewind sibling worktree branches!).
    branch_after = _current_branch(root)
    if raw_after.head_commit != before.head_commit or branch_after != branch_before:
        reasons.append(
            f"branch/HEAD modified during the run ({branch_before}@{before.head_commit[:12]} -> {branch_after}@{raw_after.head_commit[:12]})"
        )
        try:
            if branch_before:
                git(root, "checkout", "-f", branch_before)
            else:
                git(root, "checkout", "-f", "--detach", before.head_commit)
            git(root, "reset", "--hard", before.head_commit)
            git(root, "read-tree", "--reset", index_tree_before)
            reasons.extend(_delete_worker_branch_if_created(root, branch_after, branch_before, known_branches_before))
            for rel, entry in backups.items():
                _restore_backup_entry(root / rel, entry)
        except (OSError, subprocess.CalledProcessError) as exc:
            reasons.append(f"failed to restore branch/HEAD: {exc}")
            reasons.extend(_recover_corrupt_git(root, git_dir, branch_before, before.head_commit, index_tree_before, known_branches_before, backups))

    # 5. Detect index-only staging tampering or corrupted/unmerged index, preserving pre-run staged tree.
    try:
        index_tree_after = git(root, "write-tree").decode("utf-8").strip()
    except subprocess.CalledProcessError:
        index_tree_after = "<corrupted>"
    if index_tree_after != index_tree_before:
        reasons.append("git index staged/unmerged state changed during worker run (restored)")
        proc = subprocess.run(["git", "-C", str(root), "read-tree", "--reset", index_tree_before], capture_output=True, check=False)
        if proc.returncode != 0:
            reasons.extend(_recover_corrupt_git(root, git_dir, branch_before, before.head_commit, index_tree_before, known_branches_before, backups))

    forbidden = FORBIDDEN[phase]
    to_revert: list[str] = []
    for rel in changed:
        zone = classify(rel, kind)
        if rel in repaired_perm_files:
            to_revert.append(rel)
            continue
        if zone in forbidden:
            reasons.append(f"{rel}: forbidden {zone} zone")
        elif not matches_any(rel, effective_allow):
            reasons.append(f"{rel}: outside allowed globs")
        else:
            continue
        to_revert.append(rel)

    reverted = []
    for rel in to_revert:
        if err := revert(root, rel, backups, tracked):
            reasons.append(err)
        else:
            reverted.append(rel)
    try:
        final = compute_snapshot(root, kind)
        for zone in forbidden:
            if getattr(final, SHA_FIELD[zone]) != getattr(before, SHA_FIELD[zone]):
                reasons.append(f"{zone} zone still drifted after revert")
    except (subprocess.CalledProcessError, OSError) as exc:
        reasons.append(f"final snapshot failed: {exc}")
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
    receipt_path.write_text(receipt.model_dump_json(indent=2) + "\n", encoding="utf-8")
    (receipt_dir / f"{run_id}.log").write_text(log, encoding="utf-8", errors="replace")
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

    p = sub.add_parser("list-zone")
    p.add_argument("--repo", default=str(REPO_ROOT))
    p.add_argument("--expect-kind", choices=["rustright", "rightkit"])
    p.add_argument("--zone", action="append", required=True, choices=["oracle", "prod", "test"])
    p.set_defaults(func=cmd_list_zone)

    p = sub.add_parser("write-lock")
    p.add_argument("--repo", default=str(REPO_ROOT))
    p.add_argument("--expect-kind", choices=["rustright", "rightkit"])
    p.add_argument("--phase", required=True, choices=["TEST_ONLY", "PROD_FIX_ONLY"])
    p.add_argument("--out", default=LOCK_NAME)
    p.add_argument("--require-clean", action="store_true")
    p.add_argument("--expect-commit")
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
