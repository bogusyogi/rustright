"""Read and verify Gate's stored receipts and sealed products."""
import hashlib
import json
import os
from pathlib import Path
import re
import struct
import tarfile
import zipfile
import subprocess

HEX40 = re.compile(r"[0-9a-f]{40}")
HEX64 = re.compile(r"[0-9a-f]{64}")
TARGETS = ("macos-arm64", "macos-x86_64", "linux-x86_64", "linux-arm64", "windows-x86_64")


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def sha(data):
    return hashlib.sha256(data).hexdigest()


def checked_file(path, root):
    path, root = Path(path), Path(root)
    require(path.is_absolute() and root.is_absolute(), "absolute paths required")
    require(path.resolve(strict=True) == path and root.resolve(strict=True) == root,
            "symbolic links are not accepted")
    require(path.is_relative_to(root) and path.is_file(), "file outside selected home")
    return path


def gate_env(home, target=None):
    home = Path(home)
    require(home.is_absolute() and home.is_dir() and home.resolve() == home, "invalid Gate home")
    env = dict(os.environ, GATE_HOME=str(home))
    env.pop("GATE_RELEASE_TARGET", None)
    if target is not None:
        require(target in TARGETS, "invalid release target")
        env["GATE_RELEASE_TARGET"] = target
    return env


def git(root, *args):
    return subprocess.check_output(["git", "--no-optional-locks", "-C", str(root), *args], text=True).strip()


def checkout(root, commit):
    require(HEX40.fullmatch(commit), "invalid commit")
    require(git(root, "rev-parse", "HEAD") == commit, f"{root}: wrong HEAD")
    require(not git(root, "status", "--porcelain"), f"{root}: dirty checkout")
    return git(root, "rev-parse", "HEAD^{tree}")


def release_settings(path):
    """Refuse malformed settings or a different release before any signing."""
    raw = path.read_bytes()
    settings = json.loads(raw)
    require(isinstance(settings, dict) and settings.get("product") == "rustright"
            and settings.get("repository") == "bogusyogi/rustright"
            and settings.get("targets") == {t: "bin/gate.exe" if t.startswith("windows") else "bin/gate"
                                             for t in TARGETS}, "unexpected Gate release settings")
    return sha(raw)


def verify_gate(gate, expected):
    gate = Path(gate)
    require(HEX64.fullmatch(expected) and gate.is_absolute() and gate.is_file()
            and gate.resolve() == gate and digest(gate) == expected, "Gate executable digest mismatch")
    return gate


def stored(gate, home, root, commit, workspace, target=None):
    """Return verified relative product names mapped to absolute sealed files."""
    home, root = Path(home), Path(root)
    tree = checkout(root, commit)
    env = gate_env(home, target)
    raw = subprocess.check_output([str(gate), "stored", str(root), "--commit", commit,
                                   "--workspace", workspace, "--to", "build"], env=env)
    doc = json.loads(raw)
    require(doc["commit"] == commit and doc["tree"] == tree and doc["build_status"] == "pass"
            and doc["class_a"] == "pass" and doc["tests_status"] == "pass", "Gate stored did not pass")
    require(HEX64.fullmatch(doc["build_digest"]) and HEX64.fullmatch(doc["test_digest"]),
            "missing receipt digests")
    candidates = []
    for path in (home / "results").glob(f"*/{tree}/build.json"):
        if digest(path) == doc["build_digest"]:
            candidates.append(path)
    require(len(candidates) == 1, "ambiguous or missing build receipt")
    build_file = checked_file(candidates[0], home)
    test_file = checked_file(build_file.with_name("test.json"), home)
    require(digest(test_file) == doc["test_digest"], "test receipt digest mismatch")
    build, tests = json.loads(build_file.read_bytes()), json.loads(test_file.read_bytes())
    require(build["schema"] == "rustright.build/1" and tests["schema"] == "rustright.test/1"
            and build["commit"] == tests["commit"] == commit
            and build["tree"] == tests["tree"] == tree
            and build["status"] == tests["status"] == "pass"
            and tests["build_digest"] == doc["build_digest"], "receipt identity or link mismatch")
    space = build["workspaces"][workspace]
    require(space["status"] == "pass" and HEX64.fullmatch(space["context_digest"]), "invalid workspace receipt")
    preflight_digest = space.get("preflight_digest", build["preflight_digest"])
    preflight = (build["preflight_receipts"][preflight_digest] if "preflight_digest" in space
                 else build["preflight_receipt"])
    require(sha(preflight.encode()) == preflight_digest, "preflight digest mismatch")
    pf = json.loads(preflight)
    require(pf["schema"] == "rustright.preflight/1" and pf["commit"] == commit and pf["tree"] == tree
            and pf["status"] == "pass" and workspace in pf["named"], "invalid preflight receipt")
    outcomes = [r for r in tests["outcomes"] if r["workspace"] == workspace]
    require(outcomes and all(r["status"] == "pass" and HEX64.fullmatch(r["key"]) for r in outcomes)
            and len({r["name"] for r in outcomes}) == len(outcomes), "incomplete workspace tests")
    rows = doc["workspaces"][workspace]
    require(rows["build_status"] == "pass" and not rows["not_stored"], "missing stored steps")
    steps = {s["name"]: s for s in space["steps"]}
    require(len(steps) == len(space["steps"]), "duplicate build steps")
    products = {}
    for row in rows["stored"]:
        step = steps[row["step"]]
        folder = Path(row["folder"])
        require(step["status"] == "pass" and step["folder"] == str(folder)
                and step["sha256"] == row["sha256"] and row["class"] == "build"
                and folder.parent == home / "artifacts" and HEX64.fullmatch(folder.name),
                "stored step does not match build receipt")
        for rel, want in row["sha256"].items():
            require(re.fullmatch(r"[A-Za-z0-9_./-]+", rel) and ".." not in Path(rel).parts
                    and not Path(rel).is_absolute() and HEX64.fullmatch(want), "invalid product")
            path = checked_file(folder / rel, home)
            require(digest(path) == want and rel not in products, "changed or duplicate product")
            products[rel] = path
    require(products, "no sealed products")
    return products


def binary_target(path, target, commit):
    """Check executable format, architecture and the embedded commit before signing."""
    data = Path(path).read_bytes()
    require(commit.encode("ascii") in data, "binary lacks requested commit")
    if target.startswith("macos-"):
        require(data[:4] == b"\xcf\xfa\xed\xfe" and len(data) >= 8, "invalid Mach-O")
        cpu = struct.unpack_from("<I", data, 4)[0]
        require(cpu == {"macos-arm64": 0x0100000c, "macos-x86_64": 0x01000007}[target],
                "wrong Mach-O architecture")
    elif target.startswith("linux-"):
        require(data[:5] == b"\x7fELF\x02" and data[5] == 1 and len(data) >= 20, "invalid ELF")
        machine = struct.unpack_from("<H", data, 18)[0]
        require(machine == {"linux-x86_64": 62, "linux-arm64": 183}[target], "wrong ELF architecture")
    else:
        require(target == "windows-x86_64" and data[:2] == b"MZ" and len(data) >= 64, "invalid PE")
        offset = struct.unpack_from("<I", data, 60)[0]
        require(offset + 6 <= len(data) and data[offset:offset+4] == b"PE\0\0"
                and struct.unpack_from("<H", data, offset+4)[0] == 0x8664, "wrong PE architecture")

def verify_archive(path, target, expected):
    """Compare the sole program in the packed release with its signing output."""
    if target.startswith('windows'):
        with zipfile.ZipFile(path) as archive:
            require(sorted(archive.namelist()) == ['./bin/', './bin/gate.exe'], 'unexpected Windows archive')
            actual = sha(archive.read('./bin/gate.exe'))
    else:
        with tarfile.open(path, 'r:gz') as archive:
            entries = archive.getmembers()
            require(len(entries) == 2 and entries[0].isdir() and entries[0].name == 'bin'
                    and entries[1].isfile() and entries[1].name == 'bin/gate', 'unexpected Gate archive')
            actual = sha(archive.extractfile(entries[1]).read())
    require(actual == expected, f'wrong packed executable for {target}')
