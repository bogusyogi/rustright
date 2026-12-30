"""Exercise the live worktree export in RightKit with an ignored/forced file pair."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repo", type=Path)
    args = parser.parse_args()
    repo = args.repo.resolve()
    script = repo / "scripts/preflight.mjs"
    rev = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()
    expected = subprocess.check_output(["git", "show", rev + ":scripts/preflight.mjs"], cwd=repo)
    if script.read_bytes().replace(b"\r\n", b"\n") != expected:
        raise SystemExit("Preflight differs from selected revision")
    with tempfile.TemporaryDirectory(prefix="rk-h125a-") as tmp:
        work = Path(tmp)

        def git(*args):
            subprocess.run(["git", *args], cwd=work, check=True, capture_output=True)

        def check(tracked=False):
            result = subprocess.run(["node", str(script), "--repo", str(work), "--worktree",
                                     "--only", "eol-pinned"], cwd=repo, text=True,
                                    capture_output=True, timeout=90)
            text = result.stdout + result.stderr
            if result.returncode != int(tracked) or (tracked and "target/output.txt" not in text):
                raise AssertionError(text[:1000])
            return "rejected" if tracked else "pass"

        git("init", "-q")
        (work / "scripts").mkdir()
        (work / "scripts/preflight.mjs").write_bytes(expected)
        (work / ".gitignore").write_bytes(b"/target/\n")
        (work / ".gitattributes").write_bytes(b"* text eol=lf\ntarget/** !eol\n")
        git("add", ".")
        git("-c", "user.name=Fixture", "-c", "user.email=test@example.invalid",
            "-c", "commit.gpgsign=false", "commit", "-qm", "Fixture")
        empty = check()
        (work / "target").mkdir()
        (work / "target/output.txt").write_bytes(b"generated\r\n")
        git("check-ignore", "--quiet", "target/output.txt")
        ignored = check()
        git("add", "-f", "target/output.txt")
        git("-c", "user.name=Fixture", "-c", "user.email=test@example.invalid",
            "-c", "commit.gpgsign=false", "commit", "-qm", "Tracked target control")
        print(json.dumps(dict(case="H125a", revision=rev, empty=empty, ignored=ignored,
                              tracked=check(True), probe=hashlib.sha256(Path(__file__).read_bytes()).hexdigest())))


if __name__ == "__main__":
    main()
