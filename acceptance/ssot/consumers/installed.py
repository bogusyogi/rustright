"""A07. Run only on an explicitly selected disposable native application checkout."""
import csv
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time
import uuid

from consumer_support import Blocked
from packlib import digest, read_json, safe_relative

HERE = Path(__file__).resolve().parent
IDS = ["RK-INSTALLED-P", "RK-INSTALLED-N"]


def extra_cases():
    pairs = [("positive", "Package the selected application and run its real installed QA and all required journeys"),
             ("negative", "Withdraw only the installed QA receipt and require publication admission to refuse that precise release")]
    return [dict(id=cid, polarity=pol, group_id="A07", execution_kind="installed-application",
                 title=title, action=title, expected=title, platforms=["windows","macos"],
                 record_ids=["L29","L104","L146","LR17B-2"], paired_case_id=IDS[1-i],
                 setup="Disposable native application host with trusted app source, matching managed gate, signing and approved QA runner.",
                 oracle="Public RightKit package command, SHA-256 of the sealed installer, native installation event, authenticated receipt and production publication decision.",
                 implementation=dict(status="implemented", file="consumers/installed.py", function="journey_installed", test_ids=[cid]))
            for i, (cid, (pol, title)) in enumerate(zip(IDS, pairs))]


def check(condition, message):
    if not condition:
        raise ValueError(message)


def selected(source, expected=None):
    def git(*args):
        return subprocess.check_output(["git", *args], cwd=source, timeout=20, text=True,
                                       stderr=subprocess.DEVNULL).strip()
    check(Path(git("rev-parse", "--show-toplevel")).resolve() == source, "Expected the product repository root")
    match = re.fullmatch(r"(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([\w.-]+/[\w.-]+?)(?:\.git)?/?",
                         git("remote", "get-url", "origin"))
    with (HERE.parent / "Right-Suite-Delivery-Matrix.csv").open(encoding="utf-8-sig", newline="") as f:
        products = {row["repository"].lower():row for row in csv.DictReader(f)}
    check(match and match[1].lower() in products, "Application origin is outside the audited selection")
    product = products[match[1].lower()]
    check(product["delivery_order"] in {"primary","remaining_named_scope"} and product["repository"] != "Orthic-Labs/legion",
          "Select a required desktop application rather than an optional or deferred project")
    sha = expected or product["source_commit"]
    check(re.fullmatch("[a-f0-9]{40}", sha) and git("rev-parse","HEAD") == sha and not git("status","--porcelain"),
          "Product checkout must be clean and at its exact selected commit")
    return dict(repository=product["repository"], commit=sha, tree=git("rev-parse","HEAD^{tree}"))


def validate_receipt(receipt, product, identity, platform, files):
    native = {"mac":"macos", "win":"windows"}[platform]
    check(receipt["status"] == receipt["evidence"]["status"] == "passed" and receipt["stage"] == "installed"
          and receipt["commit"] == product["commit"] and receipt["tree"] == product["tree"]
          and receipt["platform"] == platform and receipt["releaseId"] == identity["release"],
          "Installed QA receipt names a different artifact, source, stage or native host")
    check({a["name"]:a["sha256"] for a in receipt["artifacts"]} == files and len(receipt["artifacts"]) == len(files)
          and files[identity["installer"]] == identity["sha256"], "Installed QA did not receive the sealed installer")
    journey = receipt["journeys"]
    check(journey["tree"] == product["tree"] and journey["hostOs"] == journey["selectionPlatform"] == native
          and journey["verdict"] == "passed" and re.fullmatch("[0-9a-f]{64}", journey["manifest"]["sha256"])
          and journey["validator"]["accepted"] is True and journey["validator"]["exitCode"] == 0
          and journey["validator"]["runnerSha256"] == receipt["runner"]["sha256"]
          and journey["runId"] and re.fullmatch("[0-9a-f]{64}", journey["receiptSha256"]),
          "Missing native journeys or mismatched approved runner")
    required = set(journey["required"])
    actual = [x["id"] for x in journey["results"] if x["releaseCritical"] and x["status"] == "passed"]
    check(required and len(required) == len(journey["required"]) == len(actual) and set(actual) == required
          and len({x["id"] for x in journey["results"]}) == len(journey["results"]),
          "Missing, duplicate or substituted mandatory installed journey")
    check(receipt["required"] and all(x["status"] == "passed" and x["evidenceChecks"] and
          all(y["status"] == "passed" for y in x["evidenceChecks"]) for x in receipt["required"]),
          "Unproved mandatory installed checks")
    run = receipt["execution"]
    check(run["runnerPids"] and run["sealerPid"] > 0 and
          run["timingsMs"]["install" if platform == "win" else "mount"] is not None,
          "No native install or mount during QA")
    return dict(digest=receipt["digest"], required=sorted(required), journeys=journey["receiptSha256"],
                manifest=journey["manifest"], tree=journey["tree"], platform=native,
                run=journey["runId"], runner=receipt["runner"]["sha256"], execution=run,
                checks=[row["id"] for row in receipt["required"]])


def journey_installed(r):
    platform = {"darwin":"mac","win32":"win"}.get(sys.platform)
    if not platform:
        for cid in IDS:
            r.finish(cid, "not_run", "RightKit installs sealed NSIS or DMG artifacts on Windows and macOS only.")
        return
    if not r.product:
        raise Blocked("No selected disposable application checkout. Engine fixtures cannot prove installed QA.")
    source = r.product
    product = selected(source, r.product_commit)
    r.record(product)
    if not r.native:
        raise Blocked("Native mode required for real product acceptance")
    if platform == "win" and os.environ.get("RIGHT_RELEASE_QA_ALLOW_INSTALL") != "1":
        raise Blocked("Windows setup is allowed only on a disposable native VM opted into RightKit installed QA")
    config = safe_relative(source, r.product_config)
    if not config.is_file():
        raise Blocked("Release configuration unavailable in selected checkout")
    subprocess.check_call(["git","ls-files","--error-unmatch","--",config.relative_to(source)],
                          cwd=source, stdout=subprocess.DEVNULL)
    state = safe_relative(source, ".right-release")
    for name in ("sealed", "qa"):
        folder = safe_relative(state, name)
        check(not folder.exists() or not any(folder.iterdir()), "Use a disposable checkout with no earlier seals or QA receipts")
    release = r.root / "packages/release"
    cli = release / "cli/right-release.mjs"
    sha = product["commit"]
    relative = config.relative_to(source).as_posix()
    product.update(config=relative, config_sha256=digest(config))
    env = dict(r.env, GITHUB_ACTIONS="", RK_GATE="")
    def invoke(args, timeout=180, *, program="node"):
        # Record digests and the specific structured observations below. Avoid
        # publishing raw app logs, credentials, or local account information.
        argv = list(map(str, [program, *args]))
        t = time.monotonic()
        p = subprocess.run(argv, cwd=source, env=env, capture_output=True, timeout=timeout,
                           creationflags=subprocess.CREATE_NO_WINDOW if os.name=="nt" else 0)
        r.record(dict(argv=argv, code=p.returncode, seconds=round(time.monotonic()-t,3),
                      stdout_sha256=hashlib.sha256(p.stdout).hexdigest(), stderr_sha256=hashlib.sha256(p.stderr).hexdigest()))
        check(p.returncode == 0, "Production application operation failed: " + " ".join(argv[:3]))
        return p

    # The public launcher has four routes. First resolve the managed engine
    # and admit the source through that entry. The package stage belongs to
    # the engine, whose committed steps call right-release package.
    baseline = invoke([release / "bin/rightkit-gate.mjs", "--repo", source, "--commit", sha,
                       "--to", "preflight", "--json"], 600)
    admitted = json.loads(baseline.stdout)
    door = admitted["door"]
    managed = Path(door["engine_path"]).resolve(strict=True)
    check(door["schema"] == "rightkit.gate-result/1" and door["engine_commit"] == r.commit
          and door["engine_sha256"] == digest(managed) == digest(r.gate) and door["stage"] == "preflight"
          and door["exit_code"] == 0 and door["status"] == admitted["final"] == "pass"
          and admitted["commit"] == sha and admitted["tree"] == product["tree"],
          "Application preflight did not admit this exact engine and source tree")
    gate = invoke(["ci", source, "--commit", sha, "--to", "package", "--json"], 3600, program=managed)
    built = json.loads(gate.stdout)
    check(built["commit"] == sha and built["tree"] == product["tree"] and built["to"] == "package"
          and built["final"] == built["class_a"]["status"] == "pass" and digest(managed) == door["engine_sha256"],
          "Application package stage did not complete on the admitted engine")
    native = "windows" if platform == "win" else "mac"
    manifests = list((state / "sealed").glob("*/" + native + "/release-manifest.json"))
    check(len(manifests) == 1, "Package must create exactly one new sealed native release")
    seal = safe_relative(source, manifests[0].relative_to(source).as_posix())
    release_id = seal.parent.parent.name
    check(read_json(seal)["commit"] == sha and read_json(seal)["releaseId"] == release_id,
          "Incorrect package source commit or release identity")
    invoke([cli,"admit-seal","--repo",source,"--commit",sha])
    def admit(mode):
        p = invoke([HERE/"installed_admission.mjs", release, relative, seal.parent, sha, platform, mode])
        doc = json.loads(p.stdout.decode("utf-8").splitlines()[-1])
        r.record(dict(operation=mode, result=doc))
        return doc
    identity = admit("inspect")
    files = {row["name"]:row["sha256"] for row in read_json(seal)["files"]}
    check(files and len(files) == len(read_json(seal)["files"]) and
          digest(safe_relative(seal.parent, identity["installer"])) == identity["sha256"], "Sealed installer bytes differ")
    receipt_path = safe_relative(state,"qa/" + release_id + "/" + native + "/installed.receipt.json")
    check(not receipt_path.exists(), "Refusing to overwrite an existing QA receipt")
    qa = invoke([cli,"qa","--config",relative,"--platform",platform,"--stage","installed","--release",release_id],3600)
    stderr = qa.stderr.decode("utf-8", errors="replace").splitlines()
    events = [json.loads(s[5:]) for s in stderr if s.startswith("[qa] {")]
    action, field = ("installed-qa-installed","installer") if platform=="win" else ("installed-qa-mounted","dmg")
    check([e.get(field) for e in events if e.get("event")==action] == [identity["installer"]]
          and any(line.startswith("[qa] binary ") and line.endswith(" source=installed") for line in stderr),
          "The QA runner did not select the installed payload of this exact installer")
    check(receipt_path.is_file() and not receipt_path.is_symlink(), "Missing fresh QA receipt")
    outcome = validate_receipt(read_json(receipt_path), product, identity, platform, files)
    saved = digest(receipt_path)
    original = admit("good")
    def current(row):
        return {k:v for k,v in row.items() if k!="decision"} == identity and digest(seal) == identity["seal"]
    def passed(row):
        return (current(row) and row["decision"].get("status") == "passed"
                and row["decision"].get("receiptDigest") == outcome["digest"]
                and bool(row["decision"].get("checkedAt")))
    check(passed(original) and dict(selected(source,sha), config=relative, config_sha256=digest(config)) == product,
          "Installed QA did not satisfy production publication admission")
    r.check(IDS[0], True, dict(application=product, engine=r.commit, binary=digest(r.gate), rightkit=r.pin,
                              identity=identity, installation=action, receipt=outcome, receipt_file_sha256=saved))
    # Only this run's newly generated receipt moves, within its own directory.
    # Restore it unconditionally. A third admission checks that refusal was reversible.
    parked = receipt_path.with_name(".acceptance-" + uuid.uuid4().hex)
    receipt_path.rename(parked)
    try:
        missing = admit("missing")
    finally:
        if receipt_path.exists():
            raise RuntimeError("Unexpected replacement QA receipt. Original retained at " + str(parked))
        parked.rename(receipt_path)
    restored = admit("restored")
    # Every real admission writes a new checkedAt timestamp.
    recovered = passed(restored) and digest(receipt_path) == saved
    r.check(IDS[1], current(missing) and missing["decision"].get("code") == "QA_ADMISSION_REFUSED"
            and missing["decision"].get("status") == "refused" and recovered,
            dict(application=product, identity=identity, decision=missing["decision"], restored=recovered))
