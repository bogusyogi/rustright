"""A real pre-Go parser and a separate candidate home, with no live install."""
import json
import os
from pathlib import Path
import subprocess

from harness import Blocked, require, sha256


LEGACY = "1d8f442e9db05cf57bf74524bd79d9217efefbaa"
SRC_TREE = "3a9e8494e60cc1d82e5bb853cc8d4f7ea5dfcc04"


def installed_files(root):
    files = {}
    for path in sorted(root.rglob("*")):
        require(not path.is_symlink(), "Unexpected link in isolated installation")
        st = path.stat()
        files[path.relative_to(root).as_posix()] = {
            "mode": st.st_mode, "digest": sha256(path) if path.is_file() else None}
    return files


def build_legacy(run, installed):
    source = run.args.previous_source
    if not source or not run.go:
        raise Blocked("Requires --previous-source at " + LEGACY + " and a real Go toolchain")
    source = Path(source).resolve(strict=True)

    def git(*args):
        return subprocess.check_output(["git", *args], cwd=source, text=True, timeout=30).strip()

    def clean():
        require(git("rev-parse", "HEAD") == LEGACY
                and git("rev-parse", "HEAD:qualification-gate/src") == SRC_TREE
                and not git("status", "--porcelain", "--untracked-files=all"),
                "Legacy checkout must be clean and at the exact pre-Go version")

    clean()
    binary = installed / ("gate.exe" if os.name == "nt" else "gate")
    subprocess.run([run.go, "build", "-trimpath", "-buildvcs=true", "-o", str(binary), "."],
                   cwd=source / "qualification-gate" / "src", check=True, timeout=180,
                   env=dict(os.environ, GOFLAGS="", GOWORK="off", GOPROXY="off", GOTOOLCHAIN="local"))
    clean()
    build = subprocess.check_output([run.go, "version", "-m", str(binary)], text=True, timeout=20)
    require("vcs.revision=" + LEGACY in build and "vcs.modified=false" in build,
            "Old binary does not identify the pinned clean revision")
    (installed / "metadata.txt").write_text(build, encoding="utf-8")
    return binary


def upgrade(run, H):
    r = H(run, "parser-upgrade")
    installed = r.root / "installed"
    installed.mkdir()
    before = None

    def evidence(name, data):
        file = r.root / (name + ".json")
        file.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
        r.current_evidence.append(file.relative_to(run.root).as_posix())

    try:
        witness = r.root / "executed.txt"
        r.env["ACCEPTANCE_QA_WITNESS"] = str(witness)
        with r.case("parser-upgrade", "positive"):
            legacy = build_legacy(run, installed)
            require(sha256(legacy) != sha256(run.gate), "Both paths use the same parser")
            old_home = installed / "home"
            old_home.mkdir()
            (old_home / "floor.json").write_bytes((r.home / "floor.json").read_bytes())
            (installed / "pin.json").write_text(json.dumps(dict(commit=LEGACY, sha256=sha256(legacy))))
            env = dict(r.env, GATE_HOME=str(old_home), HOME=str(installed), USERPROFILE=str(installed),
                       LOCALAPPDATA=str(installed / "cache"), XDG_CACHE_HOME=str(installed / "cache"))
            r.write("go.mod", "module example.invalid/upgrade\n\ngo 1.21\n")
            r.write("upgrade_test.go", '''package upgrade
import ("os"; "testing")
func TestUpgrade(t *testing.T) {
 if err := os.WriteFile(os.Getenv("ACCEPTANCE_QA_WITNESS"), []byte("TestUpgrade"), 0600); err != nil { t.Fatal(err) }
}
''')
            ws = dict(id="qa", kind="go", toolchain=run.go_version, dir=".",
                      reads=["go.mod", "upgrade_test.go"], tests=["go test -count=1 ."])
            valid = r.config([ws])
            commit = r.commit("Go-only declaration supported by the new parser")
            argv = [str(legacy), "ci", str(r.repo), "--to", "compile", "--json"]
            p = subprocess.run(argv, cwd=r.repo, env=env, capture_output=True, text=True, timeout=45)
            rejected = json.loads(p.stdout)
            evidence("previous-parser", dict(argv=argv, code=p.returncode, build=(installed/"metadata.txt").read_text(),
                                             reply=rejected, stderr=p.stderr, declaration=valid))
            require(p.returncode == 2 and rejected.get("status") == "bad-config"
                    and rejected["commit"] == commit and "Class B is not optional" in p.stdout
                    and not witness.exists(), "Old parser must reject the new declaration before any work")
            before = installed_files(installed)
            answer = r.ci(timeout=120)
            r.pass_reply(answer)
            require(answer.value.get("commit") == commit and witness.read_text() == "TestUpgrade",
                    "Candidate must actually execute the named Go test on the same revision")
            after = installed_files(installed)
            evidence("accepted", dict(commit=commit, before=before, after=after, executed=witness.read_text()))
            require(before == after, "Qualification changed the installed parser, pin or state")
        with r.case("parser-upgrade", "negative"):
            if before is None or not witness.exists():
                raise Blocked("No successful isolated qualification")
            witness.unlink()
            ws["toolchain"] = "latest"
            invalid = r.config([ws])
            commit = r.commit("one malformed toolchain pin")
            answer = r.ci()
            after = installed_files(installed)
            evidence("rejected", dict(declaration=invalid, commit=commit, before=before, after=after,
                                      unexpected_work=witness.exists()))
            require(answer.code == 2 and answer.value.get("status") == "bad-config"
                    and answer.value.get("commit") == commit
                    and "pins its toolchain exactly" in answer.text and not witness.exists(),
                    "Expected candidate's own malformed-pin refusal before any work")
            require(before == after, "Failed admission changed the installed parser, pin or state")
    finally:
        r.close()
