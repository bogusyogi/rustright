"""Qualify the actual RightKit release tarball, launcher and admission reader.

Exercise the hosted command path with a private local gate home. No dispatch,
registry upload, signing, or installation on the host is involved.
"""
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import time

from consumer_support import Blocked

HERE = Path(__file__).resolve().parent
PACK = """
import {packCandidate} from './scripts/ci/rk-release-canary.mjs';
const [sha, version, outDir] = process.argv.slice(1);
console.log(JSON.stringify(await packCandidate({sha, version, outDir})));
"""


WS = "release-package"  # production publish-local-npm.mjs RELEASE_PACKAGE_WORKSPACE
EXTRA = [
    ("HELPER-CLEANUP-P", "F04", "Use the packaged local launcher, stop its actual services and replace the gate directory", ["L151", "S12.4-8"]),
    ("HELPER-CLEANUP-N", "F04", "Identify living helpers before replacement, then replace only after exit", ["L151", "S12.4-8"]),
    ("COLD-STORED-P", "H01", "Read the cold compile alias and release bytes through real admission", ["L31", "L186"]),
    ("PUBLICATION-P", "H02", "Read the warm archive through the public npm publication guard", ["L188", "L201"]),
    ("INSTALL-P", "I04", "Deploy the stored tarball and exercise both installed CLIs offline", ["L205", "L206"]),
    ("IDENTITY-SET-P", "H02", "Admit four named output-free test outcomes", ["L188", "L201"]),
    ("IDENTITY-SET-N", "H02", "Replace one of four outcomes with a real fifth passing identity", ["L188", "L201"]),
    ("MISSING-OUTCOME-N", "H02", "Remove one required outcome beside an intact product", ["L188"]),
    ("STALE-OUTCOME-N", "H02", "Substitute an incompatible earlier test pass for the same step", ["L188", "L201"]),
    ("PENDING-OUTCOME-N", "H02", "Refuse admission during real revalidation with the prior pass retained", ["L113", "L188"]),
    ("CANCELLED-OUTCOME-N", "H02", "Cancel that test owner and refuse admission until revalidation", ["L98", "L188"]),
    ("RESUMED-OUTCOME-P", "H02", "Readmit only after the required test actually completes", ["L98", "L188"]),
]


def extra_cases():
    return [
        dict(id="RK-" + cid, group_id=group, record_ids=records,
             polarity="positive" if cid.endswith("-P") else "negative",
             title=title, action=title,
             setup="Use the real production tarball and one committed Node fixture with an independently counted producer.",
             expected=title + ". Verify unchanged product bytes and no work during read-only admission.",
             oracle="Exact test IDs, execution ledger, process outcomes, gate stored, public archive reader and publication guard.",
             execution_kind="consumer-journey", platforms=["linux", "macos", "windows"],
             implementation=dict(status="implemented", file="consumers/packaged.py",
                                 function="journey_packaged", test_ids=["RK-" + cid]),
             qualification_limit="One installed CLI package and local admission. No signed app, hosted run or publication.")
        for cid, group, title, records in EXTRA
    ]


# Only call the admission function. No registry client, credential lookup or upload.
GUARD = """
import {gateReleaseGuard} from "./gate-release-admission.mjs";
const args = JSON.parse(process.argv[1]);
try {
  console.log(JSON.stringify(gateReleaseGuard(args)));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
"""

INSTALL = """
import {extractTarball} from './scripts/ci/rk-release-canary-leg.mjs';
console.log(JSON.stringify(extractTarball(process.argv[1], process.argv[2])));
"""


def _sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _ok(proc):
    if proc.returncode:
        raise RuntimeError(f"{proc.args[0]} exited {proc.returncode}: "
                           + (proc.stderr or proc.stdout)[-1000:])
    return proc.stdout.strip()


def _unpack(archive, folder):
    # No symlinks, devices, paths outside package/, or duplicate members.
    with tarfile.open(archive, "r:gz") as tar:
        for member in tar:
            parts = member.name.split("/")
            if (parts[0] != "package" or "\\" in member.name or ":" in member.name
                    or any(p in ("", ".", "..") for p in parts)):
                raise ValueError("Invalid package member: " + member.name)
            dest = folder.joinpath(*parts)
            if member.isdir():
                dest.mkdir(parents=True, exist_ok=True)
                continue
            if not member.isfile():
                raise ValueError("Non-file package member: " + member.name)
            dest.parent.mkdir(parents=True, exist_ok=True)
            with tar.extractfile(member) as src, dest.open("xb") as target:
                shutil.copyfileobj(src, target)


def pack_release(r):
    """Use production packCandidate, which packs git archive rather than the checkout."""
    for tool in ("node", "pnpm", "tar"):
        if not shutil.which(tool):
            raise Blocked(f"RightKit packCandidate requires {tool}")
    source = json.loads(_ok(r.run(["git", "show", f"{r.pin}:packages/release/package.json"])))
    package = json.loads(_ok(r.run(["node", "--input-type=module", "-e", PACK, r.pin,
                                    source["version"], r.out], timeout=360)))
    archive = r.out / "candidate.tgz"
    digest = _sha(archive)
    if package["sha256"] != digest:
        raise RuntimeError("Production pack receipt differs from the archive on disk")
    _unpack(archive, r.out)
    root = r.out / "package"
    meta = json.loads((root / "package.json").read_text(encoding="utf-8"))
    entry = "bin/rightkit-gate.mjs"
    if (meta["name"] != "@rightkit/release" or meta["version"] != source["version"]
            or meta["bin"]["rightkit-gate"] != entry):
        raise RuntimeError("Packed public entry or package identity differs")
    for rel in [entry, "gate/qualification-plan.mjs", "gate/scan-steps.mjs", "cli/right-release.mjs", "gate/go-door.mjs", "gate/gate-pin.mjs", "gate-release-admission.mjs"]:
        expected = _ok(r.run(["git", "rev-parse", f"{r.pin}:packages/release/{rel}"]))
        actual = _ok(r.run(["git", "hash-object", "--no-filters", root / rel]))
        if expected != actual:
            raise RuntimeError(f"Packed {rel} differs from the selected RightKit commit")
    return root, archive, digest, meta["version"]

# A second witness outside gate storage records every real producer / QA start.
# A skip has a start but no invocation, even though node ordinarily exits zero.
NODE_TEST = """
import {appendFileSync, readFileSync, existsSync, writeFileSync} from 'node:fs';
import {test} from 'node:test';
import {strict as assert} from 'node:assert';
import {createHash} from 'node:crypto';
import path from 'node:path';
const mode = '__MODE__';
function note(label) {
  appendFileSync(process.env.ACCEPTANCE_LEDGER, JSON.stringify({label, mode, pid:process.pid}) + '\\n');
}
note('test');
test('required release archive', {skip:mode === 'skip'}, async () => {
  if (mode === 'hold') {
    const marker = process.env.ACCEPTANCE_LEDGER;
    writeFileSync(marker + '.ready', String(process.pid));
    const deadline = Date.now() + 45000;
    while (!existsSync(marker + '.release')) {
      assert.ok(Date.now() < deadline, 'test release was never signalled');
      await new Promise(done => setTimeout(done, 25));
    }
  }
  note('body');
  const product = readFileSync(path.join(process.env.CARGO_TARGET_DIR, 'release.tgz'));
  assert.equal(createHash('sha256').update(product).digest('hex'), '__DIGEST__');
  assert.notEqual(mode, 'fail', 'mandatory release QA failed');
  note('pass');
});
"""


def _git(r, repo, *args):
    return _ok(r.run(["git", "-c", "core.autocrlf=false", "-c", "commit.gpgSign=false",
                      "-c", "user.name=Gate acceptance", "-c", "user.email=gate@example.invalid",
                      *args], cwd=repo))


def _commit(r, repo, label):
    _git(r, repo, "add", "-A")
    _git(r, repo, "commit", "-qm", label)
    return _git(r, repo, "rev-parse", "HEAD")


def _foreign_engine(r, binary):
    """Build a real second Git revision. No version stub or patched launcher."""
    repo = HERE.parents[2]
    src = r.out / "foreign"
    src.mkdir()
    archive = r.out / "engine-source.tar"
    _git(r, repo, "archive", "--format=tar", "-o", archive,
         f"{r.commit}:qualification-gate/src")
    _ok(r.run(["tar", "-xf", archive], cwd=src))
    _git(r, src, "init", "-q")
    revision = _commit(r, src, "Separate executable identity control")
    build = r.run(["go", "build", "-trimpath", "-buildvcs=true", "-o", binary, "."], cwd=src)
    _ok(build)
    line = _ok(r.run([binary, "version"]))
    if revision == r.commit or not line.endswith(" " + revision):
        raise RuntimeError("Second gate does not identify its actual foreign source")
    return revision


class Fixture:
    def __init__(self, r, package, archive, digest, version):
        self.r = r
        self.package = package
        self.archive = archive
        self.sha = digest
        self.version = version
        self.entry = package / "bin/rightkit-gate.mjs"
        self.repo = r.out / "repo"
        self.home = r.out / "home"
        self.ledger = r.out / "events.jsonl"
        self.bin = r.out / "gate-bin" / r.gate.name
        self.bin.parent.mkdir()
        self.repo.mkdir()
        self.home.mkdir()
        self.ledger.touch()
        shutil.copy2(r.gate, self.bin)
        self.gate_sha = _sha(r.gate)
        self.env = dict(GITHUB_ACTIONS="true", RUNNER_TEMP=str(r.out), RK_GATE=str(self.bin),
                        GATE_HOME=str(self.home), GATE_DISK_FLOOR_MB="128",
                        GATE_UNKNOWN_MEMORY_SHARE="0.01",
                        GATE_CORE_SHARE=str(1.01 / (os.cpu_count() or 1)),
                        ACCEPTANCE_LEDGER=str(self.ledger))
        floor = {"cmd": [str(r.standard)], "sha256": [_sha(r.standard)]}
        (self.home / "floor.json").write_text(json.dumps(floor), encoding="utf-8")
        _git(r, self.repo, "init", "-q")
        shutil.copy2(archive, self.repo / "source.tgz")
        shutil.copy2(HERE / "package_producer.py", self.repo / "package_producer.py")
        config = {
            "env": ["ACCEPTANCE_LEDGER"],
            "checks": [{"id": "standard", "standard": True}],
            "workspaces": [{
                "id": WS, "kind": "node", "dir": ".", "reads": ["source.tgz", "package_producer.py", "qa.test.mjs"],
                "build": [{"cmd": f'"{sys.executable}" package_producer.py build source.tgz release.tgz',
                           "reads": ["source.tgz", "package_producer.py"], "outputs": ["release.tgz"]}],
                "tests": [{"cmd": "node --test qa.test.mjs", "reads": ["qa.test.mjs"]}]
            }]
        }
        (self.repo / "gate.json").write_text(json.dumps(config), encoding="utf-8")
        self.commit_qa("initial")

    def commit_qa(self, mode):
        qa = NODE_TEST.replace("__MODE__", mode).replace("__DIGEST__", self.sha)
        (self.repo / "qa.test.mjs").write_text(qa, encoding="utf-8")
        self.commit = _commit(self.r, self.repo, mode)
        self.tree = _git(self.r, self.repo, "rev-parse", "HEAD^{tree}")
        self.r.record(dict(commit=self.commit, tree=self.tree, mode=mode, archive=self.sha))

    def events(self):
        lines = self.ledger.read_text(encoding="utf-8").splitlines()
        return [json.loads(line)["label"] for line in lines]

    def door(self, stage, *workspaces, gate=None, isolated=None, entry=None):
        argv = ["node", entry or self.entry, "--repo", self.repo, "--commit", self.commit,
                "--to", stage, "--json"]
        for name in workspaces:
            argv.extend(["--workspace", name])
        env = {**self.env, "RK_GATE": str(gate or self.bin) if self.env.get("GITHUB_ACTIONS") == "true" else ""}
        if isolated:
            # A warm cache would hide forbidden work if a refusal were ignored.
            home = self.r.out / isolated
            home.mkdir()
            shutil.copy2(self.home / "floor.json", home / "floor.json")
            env["GATE_HOME"] = str(home)
        proc = self.r.run(argv, cwd=self.repo, env=env)
        reply = json.loads(proc.stdout)
        door = reply["door"]
        if (door["stage"] != stage or door["exit_code"] != proc.returncode
                or door["schema"] != "rightkit.gate-result/1"):
            raise RuntimeError("Packaged door did not report its actual request outcome")
        self.r.record(dict(door=door, ledger=self.events()))
        return proc.returncode, reply

    def identity(self, reply):
        door = reply["door"]
        return (door.get("engine_commit") == self.r.commit
                and door.get("engine_sha256") == self.gate_sha == _sha(self.bin)
                and Path(door.get("engine_path", ".")) == self.bin
                and reply.get("commit") == self.commit)

    def read(self, operation, archive=None, to=None):
        before = self.events()
        options = {"workspace": WS, "commit": self.commit}
        if to:
            options["to"] = to
        if operation == "admit":
            options.update(archiveFile=str(archive or self.archive), version=self.version)
        proc = self.r.run(["node", HERE / "bridge.mjs", operation, self.package,
                           self.repo, json.dumps(options)], cwd=self.repo, env=self.env)
        reply = json.loads(_ok(proc))
        if self.events() != before:
            raise RuntimeError("Admission unexpectedly started a producer or test")
        return reply

    def admitted(self, reply):
        return reply["ok"] is True and not reply["problems"] and self.valid_facts(reply["facts"])

    def valid_facts(self, facts):
        return (facts["archiveSha256"] == self.sha == _sha(self.archive)
                and facts["commit"] == self.commit and facts["tree"] == self.tree
                and facts["version"] == self.version and facts["workspace"] == WS
                and facts["step"] == "build:1" and facts["rel"] == "release.tgz"
                and self.kept(facts["storedFile"]))

    def kept(self, file):
        path = Path(file).resolve()
        return path.is_relative_to(self.home / "artifacts") and _sha(path) == self.sha

    def guard(self, issue=None):
        before = self.events()
        args = dict(name="@rightkit/release", archiveFile=str(self.archive), version=self.version,
                    repo=str(self.repo), commit=self.commit, workspace=WS)
        proc = self.r.run(["node", "--input-type=module", "-e", GUARD, json.dumps(args)],
                          cwd=self.package, env=self.env)
        if self.events() != before:
            raise RuntimeError("Publication guard unexpectedly started work")
        if issue:
            return (proc.returncode == 1 and not proc.stdout
                    and "not published without the gate's own stored output" in proc.stderr
                    and issue in proc.stderr)
        if proc.returncode:
            return False
        result = json.loads(proc.stdout)
        return result.get("required") is True and self.valid_facts(result["facts"])

    def install(self, stored_file):
        # RightKit's own canary deployer, the exact gate-stored archive and
        # a fresh node_modules. Exercise both CLIs away from the source tree.
        side = self.r.out / "installed"
        modules = side / "node_modules"
        release = modules / "@rightkit" / "release"
        source = self.r.root / "node_modules" / "smol-toml"
        if not (source / "package.json").is_file():
            self.r.block("RK-INSTALL-P", "Offline install requires the pinned smol-toml package")
            return
        dependency = json.loads((source / "package.json").read_text(encoding="utf-8"))
        manifest = json.loads((self.package / "package.json").read_text(encoding="utf-8"))
        if dependency["version"] != manifest["dependencies"]["smol-toml"]:
            self.r.block("RK-INSTALL-P", "Installed smol-toml does not match the package pin")
            return
        shutil.copytree(source, modules / "smol-toml")
        meta = json.loads(_ok(self.r.run(["node", "--input-type=module", "-e", INSTALL,
                                          stored_file, release])))

        def inventory(directory):
            return {p.relative_to(directory).as_posix(): _sha(p)
                    for p in directory.rglob("*") if p.is_file()}

        expected, actual = inventory(self.package), inventory(release)
        self.r.record(dict(archive=self.sha, expected=expected, deployed=actual))
        if expected != actual or len(actual) != meta["files"]:
            self.r.check("RK-INSTALL-P", False, "Installed bytes differ from the gate archive")
            return
        bins = manifest["bin"]
        gate = release / bins["rightkit-gate"]
        versions = {}
        for name in ("rightkit-gate", "right-release"):
            versions[name] = _ok(self.r.run(["node", release / bins[name], "--version"], cwd=side))
        before = self.events()
        rc, reply = self.door("preflight", WS, entry=gate)
        self.r.check("RK-INSTALL-P",
                     set(versions.values()) == {self.version} and self.passed(rc, reply)
                     and _sha(Path(stored_file)) == self.sha and self.events() == before
                     and inventory(release) == expected,
                     dict(versions=versions, files=len(actual), archive=self.sha, entry=str(gate),
                          engine=reply["door"]))

    def denied(self, *steps):
        step = ", ".join(steps)
        read, admit = self.read("stored"), self.read("admit")
        guard = self.guard(step)
        missing = (read.get("reply") or {}).get("workspaces", {}).get(WS, {}).get("not_stored")
        self.r.record(dict(archive=self.sha, required=step, missing=missing,
                           reader_refused=not read["ok"], admission_refused=not admit["ok"],
                           publication_refused=guard))
        return (self.stored_product(read) and read["ok"] is False and admit["ok"] is False
                and missing == list(steps) and any(step in p for p in admit["problems"])
                and guard and _sha(self.archive) == self.sha)

    def outcome(self, step):
        # Locate only the actual candidate-reported step, inside this fixture.
        key = step["key"]
        if not re.fullmatch("[0-9a-f]{64}", key):
            raise RuntimeError("Invalid test key")
        path = self.home / "cache" / key[:2] / (key + ".json")
        if not path.resolve().is_relative_to(self.home / "cache"):
            raise ValueError("Outcome is outside the fixture")
        return path

    def identities(self, earlier):
        # First obtain a genuine fifth, unrelated pass. Then require exactly
        # four tests. Preserve the number of files during the identity swap.
        path = self.repo / "gate.json"
        baseline = path.read_text(encoding="utf-8")
        declaration = json.loads(baseline)
        workspace = declaration["workspaces"][0]
        workspace["tests"] = []
        for i in range(1, 6):
            name = f"qa{i}.test.mjs"
            workspace["reads"].append(name)
            workspace["tests"].append({"cmd": f"node --test {name}", "reads": [name]})
            qa = NODE_TEST.replace("__MODE__", str(i)).replace("__DIGEST__", self.sha)
            (self.repo / name).write_text(qa, encoding="utf-8")

        def run(label):
            path.write_text(json.dumps(declaration), encoding="utf-8")
            self.commit = _commit(self.r, self.repo, label)
            self.tree = _git(self.r, self.repo, "rev-parse", "HEAD^{tree}")
            return self.door("compile", WS)

        start = len(self.events())
        rc, reply = run("produce an additional unrelated passing outcome")
        passed = {s["name"]: self.outcome(s) for result in reply.get("results", [])
                  for s in result["steps"] if s["name"].startswith("test:") and s["status"] == "pass"}
        outcomes = {name: json.loads(file.read_bytes()) for name, file in passed.items()}
        required = {f"test:{i}" for i in range(1, 5)}
        valid = (self.passed(rc, reply) and set(passed) == required | {"test:5"}
                 and self.events()[start:] == ["test", "body", "pass"] * 5
                 and all(record["id"].endswith(f"/{WS}/{name}") and record["status"] == "pass"
                         for name, record in outcomes.items()))
        workspace["tests"].pop()
        if valid:
            # Retain the fifth record solely as a fault input outside the gate.
            spare = self.r.out / "unrelated.json"
            passed.pop("test:5").replace(spare)
        rc, selected = run("require exactly four independent tests")
        valid = (valid and set(passed) == required and self.passed(rc, selected) and not selected.get("jobs")
                 and self.admitted(self.read("admit")) and self.guard())
        self.r.record(dict(required=sorted(required), outcomes=outcomes, declaration=declaration))
        self.r.check("RK-IDENTITY-SET-P", valid, dict(required=sorted(required), actual=sorted(passed)))
        if valid:
            faults = [
                ("IDENTITY-SET", "test:4", spare),
                ("MISSING-OUTCOME", "test:4", None),
                ("STALE-OUTCOME", "test:1", earlier),
            ]
            for cid, name, replacement in faults:
                current = passed[name]
                original = current.read_bytes()
                original_status = json.loads(original)
                incoming = json.loads(replacement.read_bytes()) if replacement else None
                try:
                    if replacement:
                        shutil.copyfile(replacement, current)
                    else:
                        current.unlink()
                    present = [json.loads(passed[n].read_bytes()) for n in sorted(required)
                               if passed[n].exists()]
                    self.r.record(dict(removed=original_status, substituted=incoming, present=present))
                    count = 4 if replacement else 3
                    applied = len(present) == count and all(x["status"] == "pass" for x in present)
                    if cid == "IDENTITY-SET":
                        applied = applied and len({x["id"] for x in present}) == 4
                        applied = applied and incoming["id"] != original_status["id"]
                    elif cid == "STALE-OUTCOME":
                        applied = (applied and incoming["id"] == original_status["id"]
                                   and incoming["first_commit"] != original_status["first_commit"]
                                   and current != replacement)
                    refused = applied and self.denied(name)
                finally:
                    current.write_bytes(original)
                restored = self.admitted(self.read("admit")) and self.guard()
                self.r.check(f"RK-{cid}-N", refused and restored,
                             dict(fault=cid, step=name, passing_files=len(present),
                                  refused=refused, restored=restored))
        else:
            for cid in ("IDENTITY-SET", "MISSING-OUTCOME", "STALE-OUTCOME"):
                self.r.block(f"RK-{cid}-N", "No valid four-test baseline")
        path.write_text(baseline, encoding="utf-8")

    def stored_product(self, result, stage="package"):
        entries = result["entries"]
        reply = result["reply"] or {}
        return (not result["early"] and reply.get("to") == stage
                and reply.get("commit") == self.commit and reply.get("class_a") == "pass"
                and len(entries) == 1 and entries[0]["workspace"] == WS
                and entries[0]["step"] == "build:1" and entries[0]["rel"] == "release.tgz"
                and entries[0]["digest"] == self.sha
                and self.kept(Path(entries[0]["folder"]) / entries[0]["rel"]))

    def passed(self, rc, reply):
        return (rc == 0 and self.identity(reply) and reply.get("tree") == self.tree
                and reply.get("final") == "pass" and reply["door"]["status"] == "pass"
                and reply.get("class_a", {}).get("status") == "pass")

    def local(self, *args):
        # Service commands are direct only to exercise cancellation. Each
        # admission still goes through the original packaged consumer.
        return self.r.run([self.bin, *args], cwd=self.repo, env=self.env, timeout=60)

    @contextmanager
    def services(self):
        owned = []
        try:
            for operation in ("serve", "broker"):
                log = self.r.out / (operation + ".log")
                with log.open("wb") as stream:
                    proc = subprocess.Popen([self.bin, operation], cwd=self.repo,
                                            creationflags=subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0,
                                            env={**self.r.env, **self.env}, stdout=stream,
                                            stderr=subprocess.STDOUT)
                owned.append((proc, log))
                self.r.record(dict(argv=[self.bin, operation], pid=proc.pid))
            deadline = time.monotonic() + 20
            while time.monotonic() < deadline:
                status = self.local("status", "--json")
                info = json.loads(status.stdout) if status.returncode == 0 else {}
                if info.get("gate") and info.get("broker"):
                    yield owned
                    return
                time.sleep(.1)
            raise RuntimeError("The fixture gate service and broker did not become ready")
        finally:
            for proc, log in reversed(owned):
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait(timeout=10)
                self.r.record(dict(pid=proc.pid, exit_code=proc.returncode,
                                   output=log.read_text(encoding="utf-8", errors="replace")))

    def queue(self):
        reply = json.loads(_ok(self.local("run", self.repo, "--commit", self.commit,
                                         "--to", "compile", "--workspace", WS, "--json")))
        jobs = reply.get("jobs", [])
        if (len(jobs) != 1 or jobs[0].get("steps") != ["test:1"]
                or jobs[0]["workspace"] != WS or reply["commit"] != self.commit):
            raise RuntimeError("Expected one real output-free revalidation job")
        return jobs[0]["job"]

    def hold(self):
        prior = self.outcome(self.repaired)
        old_digest = _sha(prior)
        before = len(self.events())
        ready = Path(str(self.ledger) + ".ready")
        release = Path(str(self.ledger) + ".release")
        self.commit_qa("hold")
        with self.services():
            job = self.queue()
            try:
                deadline = time.monotonic() + 25
                while not ready.exists() and time.monotonic() < deadline:
                    time.sleep(.05)
                state = json.loads(_ok(self.local("status", job, "--json")))
                live = (ready.is_file() and state.get("status") == "testing"
                        and state["commit"] == self.commit and state["workspace"] == WS
                        and state.get("job") == job and self.events()[before:] == ["test"])
                refused = self.denied("pending", "test:1") if live else False
                self.r.check("RK-PENDING-OUTCOME-N", live and refused and _sha(prior) == old_digest,
                             dict(state=state, prior=old_digest, refused=refused))
            finally:
                try:
                    cancel = self.local("cancel", job)
                finally:
                    release.touch()
            stopped = json.loads(_ok(self.local("status", job, "--json")))
            refused = self.denied("test:1")
            cancelled = (live and not cancel.returncode and stopped.get("status") == "cancelled"
                         and stopped.get("job") == job and refused and _sha(prior) == old_digest
                         and self.events()[before:] == ["test"])
            self.r.check("RK-CANCELLED-OUTCOME-N", cancelled,
                         dict(job=job, status=stopped.get("status"), refused=refused))
            retry = self.queue()
            result = self.local("wait", retry, "--timeout", "30")
            done = json.loads(_ok(self.local("status", retry, "--json")))
            read = self.read("stored")
            fresh = (retry != job and result.returncode == 0 and done.get("status") == "pass"
                     and done["commit"] == self.commit and self.stored_product(read) and read["ok"]
                     and self.admitted(self.read("admit")) and self.guard()
                     and self.events()[before:] == ["test", "test", "body", "pass"])
            self.r.check("RK-RESUMED-OUTCOME-P", fresh,
                         dict(job=retry, status=done.get("status"), ledger=self.events()[before:]))

    def qa(self, mode):
        self.commit_qa(mode)
        start = len(self.events())
        rc, reply = self.door("compile", WS)
        started = self.events()[start:]
        steps = {s["name"]: s for job in reply.get("results", []) for s in job["steps"]}
        qa = steps.get("test:1", {})
        log = Path(qa.get("log", "."))
        contents = ""
        if log.is_file() and log.resolve().is_relative_to(self.home / "jobs"):
            contents = log.read_text(encoding="utf-8", errors="replace")
            self.r.record({"test": "test:1", "mode": mode, "command": qa["cmd"],
                           "contents": contents, "started": started})
        read, admit = self.read("stored"), self.read("admit")
        info = dict(mode=mode, exit_code=rc, started=started, test=qa.get("status"),
                    admitted=admit["ok"], stored=read["ok"], problems=admit["problems"])
        same_product = (steps.get("build:1", {}).get("status") == "cached"
                        and self.stored_product(read))
        if mode == "repair":
            valid = (self.passed(rc, reply) and same_product and qa.get("status") == "pass"
                     and started == ["test", "body", "pass"] and read["ok"] is True and self.guard()
                     and self.admitted(admit))
            self.repaired = qa
            self.r.check("RK-OUTPUT-FREE-REPAIR-P", valid, info)
            return valid
        if mode == "fail":
            observed = (started == ["test", "body"] and "mandatory release QA failed" in contents)
        else:
            observed = (started == ["test"] and qa.get("exit") == 1
                        and "required Node tests skipped, missing, empty or incomplete (command exit 0)" in contents
                        and re.search(r"\bskipped\s+1\b", contents, re.I))
        blocked = (self.identity(reply) and rc == 1 and reply.get("final") == "fail"
                   and qa.get("status") == "fail" and observed and same_product
                   and read["ok"] is False and admit["ok"] is False
                   and read["reply"]["workspaces"][WS]["not_stored"] == ["test:1"]
                   and any("test:1" in problem for problem in admit["problems"]) and self.guard("test:1"))
        self.r.check(f"RK-OUTPUT-FREE-{mode.upper()}-N", bool(blocked), info)

    def refused_selectors(self):
        for name, selectors, expected in [
            ("UNKNOWN", ["unknown"], "unknown workspace: unknown"),
            ("BLANK", [""], "--workspace needs a value"),
            ("DUPLICATE", [WS, WS], "duplicate workspace"),
        ]:
            before = self.events()
            rc, reply = self.door("compile", *selectors, isolated=name.lower())
            errors = reply.get("door_errors", [])
            flags = [arg for ws in selectors for arg in ("--workspace", ws)]
            read = self.local("stored", self.repo, "--commit", self.commit, "--to", "package", *flags)
            diagnostic = "unknown workspace" if name == "UNKNOWN" else "usage: gate stored"
            refused = (rc == 2 and reply["door"]["status"] == "refused"
                       and any(expected in line for line in errors)
                       and not reply.get("jobs") and not reply.get("stored")
                       and read.returncode == 2 and not read.stdout and diagnostic in read.stderr
                       and self.events() == before)
            self.r.check(f"RK-{name}-N", refused, dict(exit_code=rc, errors=errors, stored=read.stderr,
                                                       work=self.events()[len(before):]))

    def archive_mutation(self):
        # Damage only the external file. The verified stored copy remains untouched.
        candidate = self.r.out / "distribution.tgz"
        pristine = self.archive.read_bytes()
        damaged = bytearray(pristine)
        damaged[len(damaged) // 2] ^= 1
        candidate.write_bytes(pristine)
        initial = candidate.stat()
        valid = self.admitted(self.read("admit", candidate))
        candidate.write_bytes(damaged)
        os.utime(candidate, ns=(initial.st_atime_ns, initial.st_mtime_ns))
        changed = _sha(candidate)
        refused = self.read("admit", candidate)
        expected = f"no output the gate stored for {self.commit} has the SHA-256 {changed}"
        self.r.check("RK-ARCHIVE-TAMPER-N",
                     valid and refused["ok"] is False and changed != self.sha
                     and candidate.stat().st_size == initial.st_size
                     and candidate.stat().st_mtime_ns == initial.st_mtime_ns
                     and _sha(candidate) == changed and refused["facts"]["archiveSha256"] == changed
                     and len(refused["problems"]) == 1 and expected in refused["problems"][0],
                     refused["problems"])
        candidate.write_bytes(pristine)
        repair = self.read("admit", candidate)
        self.r.check("RK-ARCHIVE-REPAIR-P", _sha(candidate) == self.sha and self.admitted(repair),
                     repair["facts"])

    def cleanup_control(self):
        """Observe the binaries actually used by the packaged local entry."""
        def replace(owners, label):
            state = json.loads(_ok(self.local("status", "--json")))
            live = [{"pid": process.pid, "program": str(process.args[0]), "operation": process.args[1]}
                    for process, _ in owners if process.poll() is None]
            self.r.record(dict(owned=live, status=state, candidate=str(self.bin), phase=label))
            if live or state.get("gate") or state.get("broker"):
                return live
            original = self.bin.parent
            parked = original.with_name("retired-" + label)
            original.rename(parked)
            original.mkdir()
            shutil.copy2(self.r.gate, self.bin)
            if _sha(self.bin) != self.gate_sha or _sha(parked / self.bin.name) != self.gate_sha:
                raise RuntimeError("Replacement changed the measured gate binary")
            return []

        def request():
            code, result = self.door("preflight", WS)
            if code or not self.identity(result) or result["door"]["status"] != "pass":
                raise RuntimeError("Packaged local preflight did not use the candidate services: " + str(result)[:800])

        # Linux has no managed installation. Its packaged door is one-shot.
        # Probe the same directory with real resident helpers separately on
        # Linux. On native managed hosts the local door talks to the helpers.
        previous, original = self.env.copy(), self.bin
        managed = sys.platform in ("win32", "darwin")
        if managed:
            account = self.r.out / "disposable-user"
            local = account / "Local"
            self.env.update(GITHUB_ACTIONS="", RK_GATE="", HOME=str(account), USERPROFILE=str(account),
                            LOCALAPPDATA=str(local))
            parent = local if sys.platform == "win32" else account / "Library"
            self.bin = parent / "RustRight" / "bin" / original.name
            self.bin.parent.mkdir(parents=True)
            shutil.copy2(original, self.bin)
        before = self.events()
        try:
            if not managed:
                request()
            with self.services() as owners:
                if managed:
                    request()
            idle = replace(owners, "idle")
            self.r.check("RK-HELPER-CLEANUP-P", not idle and self.events() == before,
                         dict(exited=[p.pid for p, _ in owners], current=_sha(self.bin), surviving=idle))
            if idle:
                self.r.block("RK-HELPER-CLEANUP-N", "Unable to retire the valid baseline")
                return
            if not managed:
                request()
            with self.services() as live:
                if managed:
                    request()
                blocked = replace(live, "active")
                same = {row["pid"] for row in blocked} == {p.pid for p, _ in live}
                refused = bool(blocked) and same and all(Path(row["program"]) == self.bin for row in blocked)
                refused = refused and not self.bin.parent.with_name("retired-active").exists()
            recovered = replace(live, "recovered")
            self.r.check("RK-HELPER-CLEANUP-N", refused and not recovered and self.events() == before,
                         dict(refused_while_live=blocked, after_exit=recovered, current=_sha(self.bin)))
        finally:
            self.env, self.bin = previous, original

    def foreign(self):
        alternate = self.bin.with_name("other-gate" + self.bin.suffix)
        revision = _foreign_engine(self.r, alternate)
        before = self.events()
        rc, reply = self.door("compile", WS, gate=alternate, isolated="other-home")
        msg = f"installed gate is {revision}, the door needs {self.r.commit}; nothing ran"
        errors = reply.get("door_errors", [])
        self.r.check("RK-ENGINE-PIN-N", rc == 2 and any(msg in line for line in errors)
                     and "engine_commit" not in reply["door"] and self.events() == before
                     and not reply.get("jobs"), dict(exit_code=rc, errors=errors))


def journey_packaged(r):
    package, archive, digest, version = pack_release(r)
    entry_version = _ok(r.run(["node", package / "bin/rightkit-gate.mjs", "--version"]))
    r.check("RK-PACK-P", entry_version == version and _sha(archive) == digest,
            dict(rightkit=r.pin, archive_sha256=digest, entry_version=entry_version,
                 entry_sha256=_sha(package / "bin/rightkit-gate.mjs")))
    f = Fixture(r, package, archive, digest, version)
    rc, pre = f.door("preflight", WS)
    r.check("RK-ENTRY-P", f.identity(pre), dict(door=pre["door"], errors=pre.get("door_errors")))
    if not f.identity(pre):
        raise Blocked("No matching packaged gate entry: " + str(pre.get("door_errors")))
    ready = (f.passed(rc, pre) and pre.get("to") == "check" and not pre.get("jobs")
             and not f.events())
    r.check("RK-PREFLIGHT-P", ready, dict(exit_code=rc, ledger=f.events()))
    if not ready:
        raise Blocked("Preflight did not establish a valid baseline")

    stored = f.read("stored")
    reply = stored.get("reply") or {}
    missing = reply.get("workspaces", {}).get(WS, {}).get("not_stored", [])
    compile_proof = f.read("stored", to="compile")
    r.check("RK-PREFLIGHT-STORED-N", stored["ok"] is False and not stored["early"]
            and compile_proof["ok"] is False and compile_proof.get("reply", {}).get("to") == "build"
            and not compile_proof["early"] and f.guard("build:1, test:1")
            and not stored["entries"] and reply.get("class_a") == "pass"
            and reply.get("commit") == f.commit and reply.get("to") == "package"
            and missing == ["build:1", "test:1"], stored["problems"])

    rc, build = f.door("compile", WS)
    steps = [s for job in build.get("results", []) for s in job["steps"]]
    cold = (f.passed(rc, build) and f.events() == ["build", "test", "body", "pass"]
            and [s["name"] for s in steps] == ["build:1", "test:1"]
            and all(s["status"] == "pass" for s in steps)
            and steps[0].get("sha256") == {"release.tgz": digest}
            and f.kept(Path(steps[0]["artifacts"]) / "release.tgz"))
    r.check("RK-BUILD-P", cold, dict(exit_code=rc, ledger=f.events(), archive=digest))
    if not cold:
        raise Blocked("No qualified package baseline for downstream checks")

    cold_read = f.read("stored", to="compile")
    r.check("RK-COLD-STORED-P", cold_read["ok"] is True and f.stored_product(cold_read, "build")
            and f.admitted(f.read("admit")) and f.guard(), cold_read["entries"])
    before = f.events()
    rc, warm = f.door("compile", WS)
    r.check("RK-WARM-P", f.passed(rc, warm) and f.events() == before and not warm.get("jobs")
            and warm.get("cached") == [WS]
            and warm.get("stored", {}).get(WS, [{}])[0].get("sha256") == {"release.tgz": digest},
            dict(exit_code=rc, cached=warm.get("cached"), ledger=f.events()))
    read = f.read("stored")
    r.check("RK-STORED-P", read["ok"] is True and f.stored_product(read), read["entries"])
    admission = f.read("admit")
    accepted = f.admitted(admission)
    r.check("RK-ADMIT-P", accepted, admission)
    r.check("RK-PUBLICATION-P", accepted and f.guard(), dict(commit=f.commit, archive=f.sha))
    f.refused_selectors()
    if accepted:
        f.cleanup_control()
        f.install(admission["facts"]["storedFile"])
        f.archive_mutation()
        original = f.outcome(steps[1])
        f.identities(original)
        f.qa("fail")
        if f.qa("repair"):
            f.hold()
            f.qa("skip")
        else:
            for cid in ("RK-OUTPUT-FREE-SKIP-N", "RK-PENDING-OUTCOME-N",
                        "RK-CANCELLED-OUTCOME-N", "RK-RESUMED-OUTCOME-P"):
                r.block(cid, "No valid repaired QA baseline")
    else:
        for cid, *_ in EXTRA:
            if cid not in ("COLD-STORED-P", "PUBLICATION-P"):
                r.block("RK-" + cid, "Initial release not admitted")
        for cid in ("RK-ARCHIVE-TAMPER-N", "RK-ARCHIVE-REPAIR-P", "RK-OUTPUT-FREE-FAIL-N",
                    "RK-OUTPUT-FREE-REPAIR-P", "RK-OUTPUT-FREE-SKIP-N"):
            r.block(cid, "The original, unmodified archive was not admitted")
    f.foreign()
