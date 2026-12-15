#!/usr/bin/env python3
"""Exercise the target release fixture through RustRight and RightKit.

The only provider operation is a private R2 dry run. The tiny Node deployment
is the selected fixture, never evidence of native app signing or installation.
"""
import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time

HERE = Path(__file__).resolve().parent
PRODUCT = "release-producer"
PACKAGE = "release-package"
INVENTORY = "release-inventory"
KEY = "ssot-fixture/updates/windows/current/package.bin"
SCENARIOS = {
    "valid", "missing-outcome", "identity-swap", "output-free-failure",
    "cancelled-outcome", "pending-outcome", "skipped-outcome",
    "same-size-tamper", "unsupported-provider",
}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def read(path):
    return json.loads(path.read_text(encoding="utf-8"))


def write(path, obj):
    path.write_text(json.dumps(obj, indent=2) + "\n", encoding="utf-8")


def identity(file):
    return {"path": str(file), "sha256": hashlib.sha256(file.read_bytes()).hexdigest()}


def prepare_fixture(repo):
    """Translate only the release declaration. The four fixture commands are unchanged."""
    source = Path(repo).resolve()
    require(read(source / "fixture-contract.json")["schema"] == "rustright.target-fixture/1",
            "Expected a new target fixture")
    filename = source / "gate.json"
    config = read(filename) if filename.is_file() else {
        "checks": [{"id": "standard", "standard": True}], "workspaces": [],
    }
    ids = {ws["id"] for ws in config["workspaces"]}
    require(not ids.intersection((PRODUCT, PACKAGE, INVENTORY)), "Duplicate release workspaces")
    for variable in ("SSOT_RELEASE", "SSOT_CONSUMER"):
        if variable not in config.setdefault("env", []):
            config["env"].append(variable)
    bridge = source / "release/gate-fixture.cjs"
    require(not bridge.exists(), "Fixture adapter already present")
    shutil.copyfile(HERE / "release_fixture.cjs", bridge)
    command = "node release/gate-fixture.cjs "
    config["workspaces"].extend([
        {"id": PRODUCT, "kind": "node", "reads": ["release"],
         "build": [{"cmd": command + "producer", "outputs": ["out/product.txt"]}],
         "tests": [command + "producer-test"]},
        {"id": PACKAGE, "kind": "node", "reads": ["release"],
         "package": [{"cmd": command + "package", "outputs": ["out/package.bin"]}],
         "tests": ["node --test release/gate-fixture.cjs"]},
        {"id": INVENTORY, "kind": "node", "reads": ["release", "fixture-contract.json"],
         "tests": [command + "inventory"]},
    ])
    write(filename, config)
    toolchain = source / "rust-toolchain.toml"
    if not toolchain.exists():
        toolchain.write_text('[toolchain]\nchannel = "1.100.1"\ncomponents = ["rustfmt", "clippy"]\n',
                             encoding="utf-8")
    return {"ok": True, "step_list": identity(filename), "adapter": identity(bridge)}


class Scenario:
    def __init__(self, args):
        self.request = read(args.scenario)
        self.name = self.request["scenario"]
        require(self.request["schema"] == "rustright.release-acceptance-scenario/1"
                and self.name in SCENARIOS and self.request["send"] is False
                and self.request["required_outcome_ids"] == ["producer-test", "installed-qa"],
                "Unknown release scenario or attempted external action")
        require(os.environ.get("GATE_ACCEPTANCE_NO_SEND") == "1", "Dry-run coordinator required")
        root = args.scenario.resolve().parents[1]
        self.repo = Path(self.request["repo"]).resolve()
        self.out = Path(self.request["out"]).resolve()
        require(self.repo == root / "work/fixture" and self.out == root / "release" / self.name,
                "Release fixture paths must belong to this run")
        self.out.mkdir(parents=True)
        self.state = self.out.parent / "state"
        self.home = self.state / "home"
        self.commit = self.request["commit"]
        self.tree = self.request["tree"]
        self.root = args.rightkit.resolve()
        self.consumer = self.root / "packages/release"
        self.gate = Path(self.request["gate"]).resolve(strict=True)
        self.gate_sha = identity(self.gate)["sha256"]
        self.logs = []
        self.ledger = self.out / "admission.jsonl"
        self.ledger.touch()
        self.events = self.state / "events.jsonl"
        self.signature = self.state / "package.bin.sig"
        self.app_config = self.state / "tauri.conf.json"
        self.env = {k: v for k, v in os.environ.items() if not k.startswith(
            ("GH_", "GITHUB_", "GATE_", "RK_", "RIGHT_", "CLOUDFLARE_", "AWS_", "NPM_TOKEN"))}
        # Run the documented one-shot branch of RightKit's launcher with
        # a locally built gate. This is a fixture, not a hosted run receipt.
        self.env.update(GITHUB_ACTIONS="true", RUNNER_TEMP=str(self.state),
                        GATE_HOME=str(self.home), GATE_DISK_FLOOR_MB="128",
                        GATE_UNKNOWN_MEMORY_SHARE="0.01", GATE_CORE_SHARE=str(1.01 / (os.cpu_count() or 1)),
                        SSOT_RELEASE=str(self.state), SSOT_CONSUMER=str(self.consumer),
                        RK_GATE=str(self.state / "gate-bin" / self.gate.name),
                        RK_GATE_SPAWN_LEDGER=str(self.ledger))
        self.source = dict(commit=self.commit, tree=self.tree, gate=args.candidate_commit,
                           binary=self.gate_sha, rightkit=args.rightkit_commit,
                           run_id=os.environ["GATE_ACCEPTANCE_RUN_ID"], local_fixture=True,
                           standard=identity(args.standard.resolve(strict=True)))
        self.verify_source(self.repo, self.commit, self.tree)
        self.verify_source(self.root, args.rightkit_commit)
        version = self.call([self.gate, "version"])
        require(version.stdout.strip().endswith(" " + args.candidate_commit), "Unmatched engine")
        engine = Path(self.env["RK_GATE"])
        if self.name == "valid":
            self.home.mkdir(parents=True)
            engine.parent.mkdir()
            shutil.copy2(self.gate, engine)
            standard = self.source["standard"]
            write(self.home / "floor.json",
                  {"cmd": [standard["path"]], "sha256": [standard["sha256"]]})
            self.events.touch()
        require(identity(engine)["sha256"] == self.gate_sha, "Different consumer gate")
        self.start = len(self.entries())
        self.mode("normal")
        self.claims = {}
        self.outcomes = []
        self.verdicts = {}
        self.reads = []

    def verify_source(self, repo, commit, tree=None):
        def git(*cmd):
            return self.call(["git", "-C", repo, *cmd]).stdout.strip()

        require(git("rev-parse", "HEAD") == commit and not git("status", "--porcelain"),
                f"Different or dirty checkout at {repo}")
        if tree:
            require(git("rev-parse", "HEAD^{tree}") == tree, "Wrong selected tree")

    def call(self, argv, *, check=True):
        words = list(map(str, argv))
        start = time.time()
        proc = subprocess.run(words, cwd=self.repo, env=self.env, capture_output=True,
                              encoding="utf-8", errors="replace", timeout=90)
        log = self.out / f"command-{len(self.logs):03}.json"
        write(log, dict(argv=words, cwd=str(self.repo), exit_code=proc.returncode,
                        stdout=proc.stdout, stderr=proc.stderr, started_at=start, ended_at=time.time()))
        self.logs.append(identity(log))
        if check:
            require(proc.returncode == 0, f"Command {log.name} failed: "
                    + (proc.stderr or proc.stdout)[-1200:])
        return proc

    def mode(self, name):
        (self.state / "mode").write_text(name, encoding="utf-8")

    def entries(self):
        return [json.loads(line) for line in self.events.read_text(encoding="utf-8").splitlines()]

    def event(self, name):
        with self.events.open("a", encoding="utf-8") as f:
            f.write(json.dumps(dict(name=name, commit=self.commit, at=time.time_ns() // 1_000_000,
                                    command=self.logs[-1])) + "\n")

    def consumer_call(self, command):
        before = self.entries()
        proc = self.call(["node", "--import", (HERE / "release_observe.mjs").as_uri(), *command],
                         check=False)
        require(self.entries() == before, "Read-only admission started workload")
        return proc

    def reader(self, operation, **data):
        req = self.out / f"request-{len(self.logs):03}.json"
        write(req, {"commit": self.commit, "repo": str(self.repo), **data})
        proc = self.consumer_call([HERE / "release_consumer.mjs", operation, req])
        try:
            result = json.loads(proc.stdout)
        except ValueError:
            raise RuntimeError(f"{operation} produced no reader reply: {proc.stderr[-1200:]}") from None
        if operation in ("read", "admit"):
            self.reads.append((data["workspace"], result["stored"]["ok"]))
        return proc.returncode, result

    def read_product(self, workspace, expected_path):
        rc, answer = self.reader("read", workspace=workspace)
        stored = answer["stored"]
        require(rc == 0 and stored["ok"] and answer["record"]
                and len(stored["entries"]) == 1, f"Storage rejected {workspace}: {stored['problems']}")
        entry = stored["entries"][0]
        path = (Path(entry["folder"]) / entry["rel"]).resolve()
        require(entry["workspace"] == workspace and entry["rel"] == expected_path
                and path.is_relative_to(self.home / "artifacts") and identity(path)["sha256"] == entry["digest"],
                "Stored bytes differ from consumer reply")
        self.claims[workspace] = answer["record"]
        if workspace == PRODUCT:
            self.packaging = dict(accepted=stored["ok"], exit_code=rc,
                                  record=answer["record"], command=self.logs[-1])
        return path

    def invoke(self, workspace, check=True):
        if workspace == PRODUCT:
            args = ["node", self.consumer / "bin/rightkit-gate.mjs", "--to", "compile", "--repo", self.repo]
        else:
            args = [self.gate, "ci", self.repo, "--to", "package"]
        proc = self.call([*args, "--commit", self.commit, "--workspace", workspace, "--json"],
                         check=check)
        reply = json.loads(proc.stdout)
        require(reply["commit"] == self.commit and reply["tree"] == self.tree,
                "Execution lost the selected source")
        if workspace == PRODUCT:
            require(reply["door"]["engine_sha256"] == self.gate_sha, "Launcher used another binary")
        if check:
            require(reply["final"] == "pass", "Gate did not pass required work")
        steps = {s["name"]: s for result in reply["results"] for s in result["steps"]}
        require("test:1" in steps, "The required real test did not run")
        return proc.returncode, steps

    def outcome(self, workspace, step, status):
        path = Path(step["log"]).resolve()
        require(path.is_relative_to(self.home / "jobs"), "Gate test log outside this fixture")
        # Snapshot the actual step log before any subsequent retry.
        copy = self.out / (workspace + "-test.log")
        shutil.copyfile(path, copy)
        return dict(id={PRODUCT: "producer-test", PACKAGE: "installed-qa", INVENTORY: "inventory"}[workspace],
                    status=status, outputs=[], key=step["key"], witness=identity(copy),
                    test_log=copy.read_text(encoding="utf-8", errors="replace"))

    def cache(self, outcome):
        key = outcome["key"]
        require(re.fullmatch("[0-9a-f]{64}", key), "Unexpected gate outcome key")
        target = (self.home / "cache" / key[:2] / (key + ".json")).resolve()
        require(target.is_relative_to(self.home / "cache"), "Outcome outside the fixture")
        return target

    def valid(self):
        require(self.request["baseline"] is None, "Unexpected pre-existing evidence")
        _, steps = self.invoke(PRODUCT)
        require(steps["build:1"]["status"] == steps["test:1"]["status"] == "pass",
                "Producer or producer test did not pass")
        self.outcomes.append(self.outcome(PRODUCT, steps["test:1"], "passed"))
        self.product = self.read_product(PRODUCT, "out/product.txt")
        require(self.product.read_bytes() == self.request["expected_product_text"].encode("utf-8"),
                "Wrong product selected for packaging")
        write(self.state / "handoff.json", {**identity(self.product), "commit": self.commit})
        self.event("packaging-admission")
        _, steps = self.invoke(PACKAGE)
        require(steps["package:1"]["status"] == steps["test:1"]["status"] == "pass",
                "Packaging or installed test did not pass")
        self.outcomes.append(self.outcome(PACKAGE, steps["test:1"], "passed"))
        self.package = self.read_product(PACKAGE, "out/package.bin")
        require(self.package.read_bytes() == bytes.fromhex(self.request["expected_package_hex"]),
                "Wrong package selected for release")
        for result, marker in zip(self.outcomes, ("required-producer-observation",
                                                  "required-installed-package-observation")):
            require(marker in result["test_log"], f"Missing marker from {result['id']}")
            record = read(self.cache(result))
            require(record["kind"] == "test" and record["key"] == result["key"]
                    and record["status"] == "pass", "Missing real test pass")
            self.verdicts[result["id"]] = record
        events = self.entries()
        require([e["name"] for e in events] == [
            "producer", "producer-test", "packaging-admission", "package",
            "installed-qa", "installed-qa-complete",
        ], "Packaging started before producer approval, skipped QA or ran extra work")
        deployed = Path(events[4]["deployment"]).resolve()
        require(deployed.is_relative_to(self.state) and deployed != self.package
                and all(e["digest"] == identity(self.product)["sha256"] for e in events[:2])
                and all(e["digest"] == identity(self.package)["sha256"] for e in events[3:])
                and deployed.read_bytes() == self.package.read_bytes(),
                "Installed QA did not consume the actual stored package")
        self.signing = events[3]["signing"]
        require(events[5]["signature"] == self.signing["signature"]
                and events[5]["appConfig"] == self.signing["appConfig"],
                "Installed QA did not verify the package step's detached signature and key")
        self.publish()
        write(self.state / "baseline.json",
              dict(source=self.source, claims=self.claims, outcomes=self.outcomes,
                   packaging=self.packaging, signing=self.signing,
                   artifacts=dict(product=identity(self.product), package=identity(self.package))))

    def from_baseline(self):
        baseline = read(self.state / "baseline.json")
        require(self.source == baseline["source"] and self.request["baseline"] == baseline["artifacts"],
                "Different source or artifacts between scenarios")
        self.claims = baseline["claims"]
        self.outcomes = baseline["outcomes"]
        self.packaging = baseline["packaging"]
        self.signing = baseline["signing"]
        self.product = Path(self.request["baseline"]["product"]["path"])
        self.package = Path(self.request["baseline"]["package"]["path"])
        for file, key in ((self.product, "product"), (self.package, "package")):
            require(file.resolve().is_relative_to(self.home / "artifacts")
                    and identity(file) == self.request["baseline"][key], "Changed baseline copy")
        for outcome in self.outcomes:
            require(outcome["witness"] == identity(Path(outcome["witness"]["path"])),
                    "Changed baseline test witness")

    def verify_signature(self):
        require(identity(self.signature)["sha256"] == self.signing["signature"]
                and identity(self.app_config)["sha256"] == self.signing["appConfig"],
                "Detached signature or fixture trust root changed")
        key = read(self.app_config)["plugins"]["updater"]["pubkey"]
        rc, proof = self.reader("verify-updater", app="ssot-fixture", configuredKeyId=self.signing["keyId"],
                                configuredPublicKey=key, signature=str(self.signature), path=str(self.package))
        if self.name == "same-size-tamper":
            require(rc == 1 and proof.get("verified") is False
                    and proof.get("code") == "PUBLICATION_SIGNATURE_INVALID",
                    "Tampered bytes did not fail signature verification")
        else:
            require(rc == 0 and proof["verified"] and proof["sha256"] == identity(self.package)["sha256"]
                    and proof["publicKey"] == key and proof["keyId"] == self.signing["keyId"],
                    "RightKit did not verify the selected signed bytes")
        self.updater_proof = proof

    def provider(self):
        invalid = self.name == "unsupported-provider"
        config = self.out / "right-release.config.json"
        artifact = dict(file=str(self.package), signature=str(self.signature), key=KEY, platform="windows-x86_64")
        write(config, {"schema": 1, "app": "ssot-fixture", "version": "1.0.0",
                       "distribution": {"provider": "unsupported" if invalid else "r2-rightapps",
                                        "updaterPublicKey": self.updater_proof["publicKey"],
                                        "updaterKeyId": self.updater_proof["keyId"]},
                       "targets": {"win": {"updater": {"kind": "tauri",
                                                       "artifacts": [artifact]}}}})
        proc = self.consumer_call([self.consumer / "publish-update.mjs", "--dry-run", "--platform",
                                   "win", "--tier", "update", "--config", config])
        diagnostic = proc.stdout + proc.stderr
        if invalid:
            require(proc.returncode != 0 and "UPLOAD" not in diagnostic
                    and "distribution.provider must be r2-rightapps or github-releases" in diagnostic,
                    "Wrong provider refusal: " + diagnostic[-500:])
            return proc.returncode, [{"code": "PROVIDER_UNSUPPORTED", "message": diagnostic.strip()}]
        require(proc.returncode == 0 and diagnostic.count("UPLOAD") == 1
                and "[dry-run] UPLOAD private/" + KEY in diagnostic,
                "Did not plan exactly one private handoff: " + diagnostic[-500:])
        # publish-update deliberately omits metadata in dry runs. Route the
        # actual package to its planned destination through RightKit's local
        # byte verifier. Its dry run still opens and hashes the selected file.
        bodies = [json.loads(line) for line in proc.stdout.splitlines() if line.startswith("{")]
        require(len(bodies) == 1 and bodies[0]["appKey"] == "ssot-fixture"
                and len(bodies[0]["artifacts"]) == 1, "Missing private update registration plan")
        route = bodies[0]["artifacts"][0]["path"]
        require(route == KEY, "Private upload and registration routes differ")
        evidence = {"sha256": self.claims[PACKAGE]["entries"][0]["sha256"],
                    "sizeBytes": len(bytes.fromhex(self.request["expected_package_hex"]))}
        rc, proof = self.reader("private-dry-run", path=str(self.package), key=route, evidence=evidence)
        require(rc == 0 and Path(proof["file"]).resolve() == self.package
                and all(proof[k] == v for k, v in evidence.items()),
                "Private provider dry-run did not bind the package bytes")
        self.handoff = dict(key=route, bucket="private", dry_run=True, artifact=proof)
        return rc, []

    def publish(self):
        """Combine the genuine reader diagnostic with the measured QA state.

        'gate stored' names the missing test, not its historical exit status.
        A missing test alone is insufficient evidence for a skipped or cancelled
        test. Each such classification also requires its independent job log.
        """
        def admission(workspace, file):
            rc, answer = self.reader("admit", workspace=workspace, record=self.claims[workspace],
                                     files=[{"name": file.name, "sha256": identity(file)["sha256"]}])
            stored = answer["stored"]
            require(not stored["early"] and stored["reply"]["commit"] == self.commit
                    and stored["reply"]["class_a"] == "pass"
                    and len(stored["entries"]) == 1
                    and stored["entries"][0]["digest"] == self.claims[workspace]["entries"][0]["sha256"],
                    "Selection, Class A or physical artifact changed during admission")
            return rc, answer["refusal"], stored

        rc, reason, stored = admission(PRODUCT, self.product)
        require(rc == 0 and stored["ok"] and reason is None, "Producer admission failed")
        rc, reason, stored = admission(PACKAGE, self.package)
        self.event("publication-admission")
        if self.name in ("valid", "unsupported-provider"):
            require(rc == 0 and stored["ok"] and reason is None,
                    "Unexpected package refusal: " + str(reason))
            self.verify_signature()
            rc, errors = self.provider()
        elif self.name == "same-size-tamper":
            require(rc == 1 and stored["ok"]
                    and "the sealed file(s) package.bin are not output the gate stored" in reason,
                    "Did not specifically refuse altered package bytes")
            self.verify_signature()
            errors = [{"code": "ARTIFACT_DIGEST_MISMATCH", "message": reason}]
        else:
            state = next((o["status"] for o in self.outcomes if o["id"] == "installed-qa"), "missing")
            missing = stored["reply"]["workspaces"][PACKAGE]["not_stored"]
            expected = (["pending"] if state == "pending" else []) + ["test:1"]
            require(rc == 1 and not stored["ok"] and sorted(missing) == expected
                    and "workspace " + PACKAGE + ": the gate keeps no output for step(s)" in reason
                    and "test:1" in reason, "Did not refuse the specific missing test: " + str(reason))
            errors = [{"code": "REQUIRED_OUTCOME_" + state.upper(), "message": reason,
                       "observed_state": state, "gate_not_stored": missing}]
        self.publication = dict(accepted=rc == 0, exit_code=rc, errors=errors)

    @contextmanager
    def services(self):
        """Own only the gate service/broker started here, in this run's GATE_HOME."""
        owned = []
        try:
            for operation in ("serve", "broker"):
                log = self.out / (operation + ".log")
                with log.open("wb") as stream:
                    proc = subprocess.Popen([self.gate, operation], cwd=self.repo, env=self.env,
                                            stdout=stream, stderr=subprocess.STDOUT)
                owned.append((proc, log))
            deadline = time.monotonic() + 20
            while time.monotonic() < deadline:
                status = self.call([self.gate, "status", "--json"], check=False)
                info = json.loads(status.stdout) if status.returncode == 0 else {}
                if info.get("gate") and info.get("broker"):
                    yield
                    return
                time.sleep(.1)
            raise RuntimeError("Gate service and broker did not start")
        finally:
            for proc, log in reversed(owned):
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait(timeout=10)
                record = self.out / (log.stem + ".json")
                write(record, dict(argv=list(map(str, proc.args)), cwd=str(self.repo),
                                   pid=proc.pid, exit_code=proc.returncode,
                                   stdout=log.read_text(encoding="utf-8", errors="replace"), stderr=""))
                self.logs.append(identity(record))

    def hold(self, outcome):
        self.mode("hold")
        ready, release = self.state / "ready", self.state / "release"
        for marker in (ready, release):
            if marker.exists():
                marker.rename(self.out / ("earlier-" + marker.name))
        with self.services():
            reply = json.loads(self.call([self.gate, "run", self.repo, "--commit", self.commit,
                                          "--to", "package", "--workspace", PACKAGE, "--json"]).stdout)
            jobs = reply.get("jobs", [])
            require(len(jobs) == 1 and jobs[0]["steps"] == ["test:1"]
                    and jobs[0]["workspace"] == PACKAGE and reply["commit"] == self.commit,
                    "Revalidation did not select only installed QA")
            job = jobs[0]["job"]

            def observe(expected, status):
                actual = json.loads(self.call([self.gate, "status", job, "--json"]).stdout)
                require(actual["status"] == expected and actual["job"] == job
                        and actual["commit"] == self.commit and actual["workspace"] == PACKAGE,
                        "Unexpected job state: " + str(actual)[:400])
                self.outcomes.append(dict(id=outcome["id"], key=outcome["key"], job=job,
                                          status=status, outputs=[], witness=self.logs[-1]))

            try:
                deadline = time.monotonic() + 30
                while not ready.exists() and time.monotonic() < deadline:
                    time.sleep(.05)
                require(ready.exists(), "Installed test did not reach the hold point")
                observe("testing", "pending")
                if self.name == "pending-outcome":
                    self.publish()
            finally:
                try:
                    self.call([self.gate, "cancel", job])
                finally:
                    release.touch()
            if self.name == "cancelled-outcome":
                self.outcomes.pop()
                observe("cancelled", "cancelled")
                self.publish()
        self.check_retry("hold")

    def check_retry(self, mode):
        # Never permit a new product, a repackage, or a completed test in these faults.
        work = [e for e in self.entries()[self.start:] if e["name"] != "publication-admission"]
        require(len(work) == 1 and work[0]["name"] == "installed-qa" and work[0]["mode"] == mode
                and work[0]["digest"] == identity(self.package)["sha256"],
                "The sole mutation did not affect only installed QA")

    def failed_test(self):
        mode = "fail" if self.name == "output-free-failure" else "skip"
        self.mode(mode)
        rc, steps = self.invoke(PACKAGE, check=False)
        test = steps["test:1"]
        self.check_retry(mode)
        require(rc == 1 and test["status"] == "fail" and steps["package:1"]["status"] == "cached",
                "Gate accepted a failed or skipped required test, or rebuilt the package")
        log = Path(test["log"]).read_text(encoding="utf-8", errors="replace")
        observed = "required-installed-package-observation" in log
        if mode == "fail":
            require(test["exit"] == 1 and observed, "Failure unrelated to the intended QA assertion")
            status = "failed"
        else:
            gate_refused_skip = (
                test["exit"] == 1
                and "required Node tests skipped, missing, empty or incomplete (command exit 0)" in log
            )
            require((test["exit"] == 0 or gate_refused_skip) and re.search(r"\bskipped\s+1\b", log, re.I) and not observed,
                    "Skipped QA was not observed in real Node test output")
            status = "skipped"
        self.outcomes.append(self.outcome(PACKAGE, test, status))
        self.publish()

    def negative(self):
        self.from_baseline()
        if self.name == "unsupported-provider":
            self.publish()
            return
        if self.name == "same-size-tamper":
            stat = self.package.stat()
            data = bytearray(self.package.read_bytes())
            data[-1] ^= 1
            self.package = self.out / self.package.name
            self.package.write_bytes(data)
            os.utime(self.package, ns=(stat.st_atime_ns, stat.st_mtime_ns))
            self.publish()
            return
        # Withdraw one authentic pass. Keep the original untouched, restore it
        # between independent faults and re-read it through the production door.
        installed = self.outcomes.pop()
        current = self.cache(installed)
        archived = self.out / "original-installed-verdict.json"
        require(read(current)["key"] == installed["key"] and read(current)["status"] == "pass",
                "The original required outcome is absent")
        current.rename(archived)
        self.verdicts["withdrawn"] = read(archived)
        try:
            if self.name in ("cancelled-outcome", "pending-outcome"):
                self.hold(installed)
            elif self.name in ("output-free-failure", "skipped-outcome"):
                self.failed_test()
            else:
                if self.name == "identity-swap":
                    _, steps = self.invoke(INVENTORY)
                    test = steps["test:1"]
                    require(test["status"] == "pass" and test["key"] != installed["key"],
                            "No genuine substitute outcome")
                    foreign = self.outcome(INVENTORY, test, "passed")
                    self.outcomes.append(foreign)
                    # Move the foreign verdict verbatim to the missing slot.
                    # Neither an identity nor a success is synthesized.
                    self.cache(foreign).rename(current)
                    require(read(current)["key"] == foreign["key"]
                            and read(current)["id"].endswith("/" + INVENTORY + "/test:1"),
                            "The substitute was not the actual other outcome")
                self.publish()
        finally:
            if current.exists():
                current.rename(self.out / "fault-verdict.json")
                self.verdicts["fault"] = read(self.out / "fault-verdict.json")
            shutil.copy2(archived, current)
            self.mode("normal")
        require(self.read_product(PACKAGE, "out/package.bin") == self.package,
                "With the original outcome restored, the gate still refuses the package")

    def run(self):
        self.handoff = None
        self.updater_proof = None
        if self.name == "valid":
            self.valid()
        else:
            self.negative()
        self.verify_source(self.repo, self.commit, self.tree)
        self.verify_source(self.root, self.source["rightkit"])
        require(identity(self.gate)["sha256"] == identity(Path(self.env["RK_GATE"]))["sha256"]
                == self.gate_sha, "Gate changed during the scenario")
        ledger = [json.loads(line) for line in self.ledger.read_text(encoding="utf-8").splitlines()]
        children = [e for e in ledger if "cmd" in e]
        requests = [e for e in ledger if "channel" in e]
        extra = [e for e in children if e["cmd"] != self.env["RK_GATE"]
                 or e["args"][0] not in ("version", "stored")]
        require(not extra and not requests, "Unexpected subprocess or request during admission")
        require({PRODUCT, PACKAGE} == {workspace for workspace, _ in self.reads}
                and len(children) == 2 * len(self.reads),
                "Each production admission read must check the pin and consult the gate once")
        for (workspace, ok), version, stored in zip(self.reads, children[::2], children[1::2]):
            expected = ["stored", str(self.repo), "--commit", self.commit,
                        "--to", "package", "--workspace", workspace]
            require(version["args"] == ["version"] and version["status"] == 0
                    and version["pid"] == stored["pid"] and stored["args"] == expected
                    and stored["status"] == (0 if ok else 1),
                    "Reader response disagrees with the observed gate command or exit status")
        events = self.entries()[self.start:]
        require(all(e["commit"] == self.commit for e in events), "Wrong commit in release events")
        return {"release": dict(
            evidence_origin="actual-gate", gate_binary_sha256=self.gate_sha, source=self.source,
            gate_command_logs=self.logs, admission_ledger=identity(self.ledger),
            child_processes=children, verdict_records=self.verdicts, events=events,
            product=identity(self.product), package=identity(self.package), outcomes=self.outcomes,
            packaging_admission=self.packaging, publication_admission=self.publication,
            private_dry_run=self.handoff, updater_signature=self.updater_proof,
            upload_attempts=len(requests),
            compiler_starts_during_admission=len(extra))}


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    commands = ap.add_subparsers(dest="command", required=True)
    prepare = commands.add_parser("prepare")
    prepare.add_argument("--repo", type=Path, required=True)
    run = commands.add_parser("run")
    for name in ("scenario", "standard", "rightkit"):
        run.add_argument("--" + name, type=Path, required=True)
    run.add_argument("--rightkit-commit", required=True)
    run.add_argument("--candidate-commit", required=True)
    args = ap.parse_args()
    try:
        result = prepare_fixture(args.repo) if args.command == "prepare" else Scenario(args).run()
    except (OSError, RuntimeError, ValueError, TypeError, KeyError, subprocess.SubprocessError) as exc:
        print(json.dumps(dict(ok=False, error=str(exc))))
        return 1
    print(json.dumps(result))
    return 0


if __name__ == "__main__":
    sys.exit(main())
