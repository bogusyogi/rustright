"""Compile a native, unqualified Gate candidate from committed sources. Sign and verify before any owner-authorized iteration install."""

import hashlib
import json
import os
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SRC = "qualification-gate/src"


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT, text=True).strip()


def main():
    revision = git("rev-parse", "HEAD")
    tree = git("rev-parse", revision + "^{tree}")
    if git("status", "--porcelain", "--", SRC, "tools/build-local.py"):
        raise SystemExit(
            "Commit Gate source changes before building a stamped candidate."
        )
    env = {
        k: v
        for k, v in os.environ.items()
        if k not in {"GOOS", "GOARCH", "GOFLAGS", "GOWORK", "GOENV", "GOEXPERIMENT"}
    }
    env.update(
        GOENV="off", GOWORK="off", GOFLAGS="", GOTOOLCHAIN="local", GOPROXY="off"
    )
    # A private archive excludes ignored files, other worktrees and concurrent edits.
    with tempfile.TemporaryDirectory(prefix="gate-source-") as tmp:
        base = Path(tmp)
        archive = base / "source.tar"
        git("archive", "--format=tar", "--output=" + str(archive), revision, SRC)
        subprocess.run(["tar", "-xf", str(archive), "-C", str(base)], check=True)
        name = "gate.exe" if os.name == "nt" else "gate"
        output = Path(tempfile.mkdtemp(prefix="gate-candidate-")) / name
        subprocess.run(
            [
                "go",
                "build",
                "-tags=gate_local",
                "-trimpath",
                "-buildvcs=false",
                "-ldflags",
                f"-X main.commit={revision}",
                "-o",
                str(output),
                ".",
            ],
            cwd=base / SRC,
            env=env,
            check=True,
        )
    with output.open("rb") as binary:
        digest = hashlib.file_digest(binary, "sha256").hexdigest()
    print(
        json.dumps(
            {
                "revision": revision,
                "tree": tree,
                "sha256": digest,
                "path": str(output),
                "qualified": False,
            }
        )
    )


if __name__ == "__main__":
    main()
