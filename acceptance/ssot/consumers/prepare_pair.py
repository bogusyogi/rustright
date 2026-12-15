"""Create an isolated RightKit candidate. The original pin remains untouched."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tarfile
import urllib.request

from run_consumers import PIN

SOURCE = Path(__file__).resolve().parent
OLD_GATE = "a29ce6bd5e55f1f4ac2633b27d38afd79e62393a"
SMOL = "j7WyPdf0CJoutMzMoPLF/bVXHtKZIT9Rb4eGeEbWw8X2t5oirjPgpL+OpaENZrILYaXqYwnVH+qgUwVbl+pUJQ=="
PINS = (
    ".github/workflows/r22-qualification-proof.yml",
    "infrastructure/rightkit-cli/internal/policy/policy.json",
    "infrastructure/rightkit-cli/testdata/apps/configs/rust-library/.github/workflows/gate.yml",
    "infrastructure/rightkit-cli/testdata/apps/tauri-multi/.github/workflows/gate.yml",
    "packages/ci/manifest.mjs",
    "packages/release/gate/gate-pin.mjs",
    "docs/gate-acceptance/README.md",
    "docs/gate-acceptance/tracker.html",
)


def git(root, *args, **env):
    return subprocess.check_output(["git", "-c", "core.autocrlf=false", "-c", "commit.gpgsign=false", *args],
                                   cwd=root, env={**os.environ, **env}, text=True).strip()


def prepare(base, dest, tgz=None):
    candidate = git(SOURCE, "rev-parse", "HEAD")
    if dest.exists() or git(base, "rev-parse", "HEAD") != PIN:
        raise ValueError("Expected the audited base and a new clone path")
    # RightKit resolves the installed TOML parser relative to the source
    # object directory. A linked worktree would reach into the base checkout.
    dest.mkdir()
    git(dest, "init", "--quiet")
    git(dest, "config", "core.autocrlf", "false")
    if os.name == "nt":
        git(dest, "config", "core.longpaths", "true")
    git(dest, "fetch", "--quiet", "--no-tags", "--depth=1", str(base), PIN)
    git(dest, "remote", "add", "origin", "https://github.com/bogusyogi/rightkit.git")
    git(dest, "checkout", "--quiet", "--detach", PIN)
    for name in PINS:
        path = dest / name
        data = path.read_bytes()
        if OLD_GATE.encode() not in data:
            raise ValueError(f"Original pin missing from {name}")
        path.write_bytes(data.replace(OLD_GATE.encode(), candidate.encode()))
    git(dest, "add", "--", *PINS)
    # A fixed identity and the engine commit date make the pairing reproducible across hosts.
    env = {}
    for role in ("AUTHOR", "COMMITTER"):
        env[f"GIT_{role}_NAME"] = "RustRight qualification"
        env[f"GIT_{role}_EMAIL"] = "acceptance@invalid.example"
        env[f"GIT_{role}_DATE"] = git(SOURCE, "show", "-s", "--format=%cI", candidate)
    git(dest, "commit", "-qm", "Bind RightKit qualification to RustRight " + candidate + " (#2382)",
        "-m", "Exercise real generated plans and require installed QA on the exact package bytes.",
        "-m", "Contract: docs/GATE-CONTRACT.md#GC-A27", **env)
    if not tgz:
        tgz = dest.parent / (dest.name + "-smol-toml-1.9.1.tgz")
        with urllib.request.urlopen("https://registry.npmjs.org/smol-toml/-/smol-toml-1.9.1.tgz", timeout=60) as r:
            with tgz.open("xb") as f:
                f.write(r.read())
    measured = base64.b64encode(hashlib.sha512(tgz.read_bytes()).digest()).decode()
    if measured != SMOL:
        raise ValueError("Unexpected smol-toml bytes")
    with tarfile.open(tgz) as archive:
        for item in archive:
            if not item.isfile() or not item.name.startswith("package/"):
                raise ValueError("Unexpected dependency member")
            item.name = item.name[len("package/"):]
            archive.extract(item, dest / "node_modules/smol-toml", filter="data")
    return dict(base=PIN, rightkit=git(dest, "rev-parse", "HEAD"), tree=git(dest, "rev-parse", "HEAD^{tree}"),
                engine=candidate, dependency_sha512=measured)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", type=Path)
    parser.add_argument("dest", type=Path)
    parser.add_argument("--tgz", type=Path)
    a = parser.parse_args()
    print(json.dumps(prepare(a.base.resolve(), a.dest.resolve(), a.tgz)))
