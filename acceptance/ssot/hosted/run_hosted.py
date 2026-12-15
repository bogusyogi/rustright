"""Read-only verification of a genuine GitHub RightKit qualification attempt."""
import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import platform
import re
import shutil
import stat
import subprocess
import sys
from zipfile import BadZipFile, ZipFile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tools"))
from packlib import SCHEMA, digest, read_json, safe_relative, suite_digest

REPOSITORY = "bogusyogi/rightkit"
WORKFLOW = ".github/workflows/r22-qualification-proof.yml"
JOBS = {"candidate-admission", "packaged-launcher (windows-2025)",
        "packaged-launcher (macos-latest)", "qualified"}
SPECS = {
    "D06": ("Observe the three paired hosted cache phases and real compiled and fresh units",
            "Change B to a retired cache path, keeping the real saved key and the other phase reports"),
    "I02": ("Verify the parent, both bound hosted requests, their single dispatches and required concluded jobs",
            "Offer another successful GitHub run instead of the requested child without dispatching again"),
    "I04": ("Verify the stored launcher, generator, native gate and checker bytes and receipts for the selected hosts",
            "Recompress the same package payload and require the production archive verifier to reject its new hash"),
}


def case_definitions():
    rows = []
    for group, pair in SPECS.items():
        for index, suffix in enumerate(("P", "N")):
            cid = "HOSTED-" + group + "-" + suffix
            rows.append(dict(id=cid, polarity=("positive", "negative")[index], title=pair[index],
                group_id=group, execution_kind="hosted-qualification", action=pair[index],
                setup="Supply the run ID and attempt of the matching RightKit qualification on GitHub.",
                expected=pair[index], platforms=["linux", "macos", "windows"],
                oracle="Original GitHub artifact digest, exact parent and child job identities, and production promotion verifier.",
                implementation=dict(status="implemented", file="hosted/run_hosted.py", function="verify", test_ids=[cid]),
                qualification_limit="The native receipts must match this pair and binary. Faults are applied to a disposable copy of these real observations."))
    return rows


class Unavailable(Exception):
    pass


def check(condition, message):
    if not condition:
        raise ValueError(message)


def ident(value):
    value = str(value)
    check(re.fullmatch(r"[1-9]\d*", value), "Expected a positive GitHub identifier")
    return value


def fetch(endpoint, output=None):
    """The repository and GET method are fixed. Never give credentials to the verifier."""
    with (output.open("xb") if output else open(os.devnull, "wb")) as file:
        result = subprocess.run(["gh", "api", "--hostname", "github.com", "--method", "GET",
                                 "repos/" + REPOSITORY + "/" + endpoint],
                                stdout=file if output else subprocess.PIPE, stderr=subprocess.PIPE, timeout=180)
    if result.returncode:
        raise Unavailable("GitHub could not read " + endpoint + ". Require read access and unexpired artifacts.")
    if not output:
        return json.loads(result.stdout)


def list_all(endpoint, field):
    rows = []
    for page in range(1, 101):
        part = fetch(endpoint + ("&" if "?" in endpoint else "?") + "per_page=100&page=" + str(page))
        rows.extend(part[field])
        if len(part[field]) < 100:
            check(part.get("total_count", len(rows)) == len(rows), "Incomplete GitHub inventory")
            return rows
    raise ValueError("Refusing an unbounded or truncated GitHub response")


def github_run(run, attempt, sha, jobs, skipped=()):
    check(re.fullmatch("[0-9a-f]{40}", sha), "Invalid expected commit")
    path = "actions/runs/" + ident(run) + "/attempts/" + ident(attempt)
    info = fetch(path)
    check(str(info["id"]) == run and str(info["run_attempt"]) == attempt
          and info["repository"]["full_name"].lower() == REPOSITORY
          and info["head_repository"]["full_name"].lower() == REPOSITORY
          and info["head_sha"] == sha and info["path"].split("@")[0] == WORKFLOW
          and info["event"] == "workflow_dispatch", "Attempt has a different source, repository or workflow")
    check(info["status"] == "completed" and info["conclusion"] == "success",
          "The bound attempt did not complete successfully")
    observed = list_all(path + "/jobs", "jobs")
    expected = {**dict.fromkeys(jobs, "success"), **dict.fromkeys(skipped, "skipped")}
    check(len(observed) == len(expected) and {j["name"] for j in observed} == set(expected)
          and all(str(j["run_id"]) == run and str(j["run_attempt"]) == attempt
                  and j["head_sha"] == sha and j["status"] == "completed" and j["conclusion"] == expected[j["name"]]
                  for j in observed), "Required hosted job missing, duplicated, skipped, failed or mismatched")
    return dict(run=run, attempt=attempt, head=sha, workflow=WORKFLOW, repository=REPOSITORY,
                url=info["html_url"], jobs={j["name"]: str(j["id"]) for j in observed})


def extract(source, destination):
    with ZipFile(source) as z:
        seen = set()
        check(sum(f.file_size for f in z.infolist()) < 1024 ** 3, "Excessive artifact size")
        for item in z.infolist():
            name = item.filename
            check(name and "\\" not in name and ":" not in name and not stat.S_ISLNK(item.external_attr >> 16),
                  "Unsafe artifact member")
            path = safe_relative(destination, name)
            check(str(path).casefold() not in seen, "Duplicate artifact member")
            seen.add(str(path).casefold())
            if not item.is_dir():
                path.parent.mkdir(parents=True, exist_ok=True)
                with z.open(item) as src, path.open("xb") as dst:
                    shutil.copyfileobj(src, dst)


def artifact(run, head, name, out, artifact_dir=None):
    items = [row for row in list_all("actions/runs/" + ident(run) + "/artifacts", "artifacts")
             if row["name"] == name and not row["expired"]]
    check(len(items) == 1, "Expected one original artifact " + name)
    item = items[0]
    check(item["workflow_run"]["head_sha"] == head and str(item["workflow_run"]["id"]) == run,
          "Artifact was made by a different run")
    path = out / (name + ".zip")
    endpoint = "actions/artifacts/" + ident(item["id"]) + "/zip"
    if artifact_dir is None:
        fetch(endpoint, path)
    else:
        # A connector can deliver original ZIP bytes on machines where the
        # signed object-store redirect is unreachable. GitHub still decides
        # which artifact belongs to this successful run, its length and hash.
        source = artifact_dir / path.name
        if not source.is_file() or source.is_symlink():
            raise Unavailable("Need the original GitHub artifact " + path.name)
        check(source.stat().st_size == item["size_in_bytes"], "GitHub artifact length differs")
        with source.open("rb") as src, path.open("xb") as dst:
            shutil.copyfileobj(src, dst)
    check("sha256:" + digest(path) == item["digest"] and path.stat().st_size == item["size_in_bytes"],
          "GitHub artifact hash or length differs")
    extract(path, out / name)
    return dict(name=name, id=str(item["id"]), sha256=digest(path), size=path.stat().st_size)


def verify(args):
    if not args.hosted_run or not args.hosted_attempt:
        raise Unavailable("Provide --hosted-run and --hosted-attempt for the matched RightKit package qualification")
    if not args.rightkit or not args.rightkit_commit or not args.standard or not shutil.which("gh"):
        raise Unavailable("Need the paired clean RightKit checkout, both binaries and authenticated gh read access")
    run, attempt = ident(args.hosted_run), ident(args.hosted_attempt)
    def git(*argv):
        return subprocess.check_output(["git", *argv], cwd=args.rightkit, text=True, timeout=20).strip()
    check(git("rev-parse", "HEAD") == args.rightkit_commit and not git("status", "--porcelain"),
          "Wrong or dirty RightKit checkout")
    tree = git("rev-parse", "HEAD^{tree}")
    if args.linux_loop:
        check(sys.platform == "linux", "Linux-only evidence requires a native Linux host")
        parent = github_run(run, attempt, args.rightkit_commit,
                            {"candidate-admission", "packaged-launcher (ubuntu-24.04)"}, skipped={"qualified"})
        prefix = "gate-package-"
    else:
        parent = github_run(run, attempt, args.rightkit_commit, JOBS)
        prefix = "qualified-gate-"
    name = prefix + args.rightkit_commit + "-" + attempt
    joined = artifact(run, args.rightkit_commit, name, args.out, args.hosted_artifact_dir)
    root = args.out / name
    options = dict(dir=str(root), commit=args.rightkit_commit, tree=tree, engine=args.candidate_commit,
                   repository=REPOSITORY, runId=run, runAttempt=attempt)
    extra = {}
    validator_file = "check.mjs"
    if args.linux_loop:
        native = artifact(run, args.rightkit_commit, "native-Linux-" + attempt, args.out, args.hosted_artifact_dir)
        native_dir = args.out / native["name"]
        extra = {"profile":"linux-loop", "native":native}
        validator_file = "check_linux.mjs"
        options.update(nativeDir=str(native_dir), inventory=digest(ROOT.parents[1]/"testkit/manifest.json"))
    input_path = args.out / "expected.json"
    input_path.write_text(json.dumps(options, indent=2), encoding="utf-8")
    env = {key: value for key, value in os.environ.items() if key.upper() in {
        "PATH", "SYSTEMROOT", "WINDIR", "TMPDIR", "TEMP", "TMP", "PATHEXT", "COMSPEC"}}
    validator = subprocess.run(["node", str(Path(__file__).with_name(validator_file)), str(args.rightkit), str(input_path)],
                               cwd=args.out, env=env, capture_output=True, encoding="utf-8", timeout=90)
    (args.out / "verifier.log").write_text(validator.stdout + validator.stderr, encoding="utf-8")
    check(not validator.returncode, "Production qualification verifier or negative control failed. See verifier.log")
    checks = json.loads(validator.stdout)
    check(checks["verified"] and checks["identical_payload"], "No verified native promotion result")
    if args.linux_loop:
        check(checks["profile"] == "linux-loop", "Wrong Linux verification profile")
        binaries = {"linux": checks["binaries"]}
        reports = {"linux": native_dir}
    else:
        summary = read_json(root / "qualification.json")
        check(digest(ROOT.parents[1]/"testkit/manifest.json") == summary["testkit_manifest_sha256"],
              "Native testkit inventory differs from the engine candidate")
        binaries = {host: [row["gate_sha256"], row["standard_sha256"]] for host, row in summary["hosts"].items()}
        reports = {h:root / "proofs" / h for h in ("windows", "macos")}
    children = {}
    for host, folder in reports.items():
        dispatch = read_json(folder / "dispatch.json")
        child = dispatch["child"]
        child_id, sha = ident(child["run_id"]), child["head_sha"]
        request = dispatch["requests"][0]["request_id"]
        detail = github_run(child_id, "1", sha, {"cache-a", "cache-b", "cache-c"})
        title = "actions/workflows/" + WORKFLOW.split("/")[-1] + "/runs?head_sha=" + sha + "&event=workflow_dispatch"
        matching = [str(r["id"]) for r in list_all(title, "workflow_runs") if request in r["display_title"].split()]
        check(matching == [child_id], "Missing or duplicate dispatch for a single bound request")
        child_name = "gate-ci-only-child-" + child_id + "-1"
        child_artifact = artifact(child_id, sha, child_name, args.out, args.hosted_artifact_dir)
        actual = args.out / child_name / "report.json"
        check(child_artifact["id"] == child["artifact_id"] and digest(actual) == child["report_sha256"],
              "Child proof bytes differ from the published native evidence")
        report = read_json(actual)
        phases = report["cache"]["phases"]
        check({r["job"]: str(r["job_id"]) for r in phases} == detail["jobs"],
              "Phase identities differ from actual GitHub jobs")
        linux = [report["engine"]["sha256"], report["engine"]["checker_sha256"]]
        check(binaries.setdefault("linux", linux) == linux, "Hosted children used different Linux bytes")
        children[host] = dict(**detail, request=request, dispatch_count=len(matching), artifact=child_artifact)
    current = {"darwin": "macos"}.get(sys.platform, platform.system().lower())
    check(binaries[current] == [digest(args.gate), digest(args.standard)],
          "Local gate and standard differ from the exact native pair qualifying the archives")
    return dict(parent=parent, artifact=joined, children=children, binaries=binaries, validation=checks, **extra)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("gate", "standard", "rightkit", "out"):
        parser.add_argument("--" + name, type=lambda s: Path(s).resolve(), required=name in ("gate", "out"))
    for name in ("candidate-commit", "rightkit-commit", "hosted-run", "hosted-attempt"):
        parser.add_argument("--" + name, required=name == "candidate-commit")
    parser.add_argument("--hosted-artifact-dir", type=Path,
                        help="Original <artifact-name>.zip files. Still requires live GitHub verification")
    parser.add_argument("--linux-loop", action="store_true",
                        help="Verify the isolated Linux acceptance job and its independent cache child")
    args = parser.parse_args()
    args.out.mkdir(parents=True)
    started = datetime.now(timezone.utc).isoformat()
    proof = None
    try:
        proof = verify(args)
        status, observed = "pass", "GitHub attempt, archive bytes, request and native identities checked"
    except Unavailable as exc:
        status, observed = "blocked", str(exc)
    except (KeyError, IndexError, OSError, TypeError, ValueError, BadZipFile, subprocess.SubprocessError) as exc:
        status, observed = "fail", str(exc)
    file = args.out / "verification.json"
    file.write_text(json.dumps(dict(status=status, observed=observed, proof=proof), indent=2) + "\n", encoding="utf-8")
    evidence = sorted(f.name for f in args.out.iterdir() if f.is_file())
    rows = []
    for case in case_definitions():
        rows.append(dict(case_id=case["id"], group_id=case["group_id"], polarity=case["polarity"],
                         observed=case["expected"] if status == "pass" else observed, evidence=evidence,
                         scope="hosted-qualification", gate_mocked=False, status=status))
    report = dict(schema=SCHEMA, run_id="hosted-" + started, scope="hosted-qualification",
        candidate=dict(commit=args.candidate_commit, binary_sha256=digest(args.gate), rightkit_commit=args.rightkit_commit),
        platform=dict(os=platform.system().lower(), arch=platform.machine()), suite_digest=suite_digest(ROOT),
        results=rows, started_at=started, finished_at=datetime.now(timezone.utc).isoformat(),
        distribution=proof, status=status, full_qualification=False, counts={status: len(rows)})
    (args.out / "results.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    print(json.dumps({"status": status, "observed": observed}))
    return {"pass": 0, "blocked": 2, "fail": 1}[status]


if __name__ == "__main__":
    raise SystemExit(main())
