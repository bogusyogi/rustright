"""Check a committed caller using the same local operations as the called job."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import time


def exercise(r, require, digest, write_json, workflow_data):
    base = r.out / "work" / "native"
    base.mkdir()
    repo = base / "app"
    home = base / "home"
    home.mkdir()
    env = dict(os.environ, HOME=str(base), USERPROFILE=str(base), GATE_HOME=str(home),
               LOCALAPPDATA=str(base / "cache"), XDG_CACHE_HOME=str(base / "cache"),
               CARGO_HOME=str(base / "cargo"), CARGO_NET_OFFLINE="true",
               RUSTUP_HOME=os.environ.get("RUSTUP_HOME", str(Path.home() / ".rustup")),
               GATE_DISK_FLOOR_MB="128", GATE_UNKNOWN_MEMORY_SHARE="0.01", GATE_CORE_SHARE="0.25",
               GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GOWORK="off", GOENV="off",
               GOTOOLCHAIN="local", GOPROXY="off", GOFLAGS="-p=2")

    def record(filename, value):
        dest = base / filename
        write_json(dest, value)
        r.commands.append(dest.relative_to(r.out).as_posix())

    def call(*argv, cwd=repo):
        r.count += 1
        start = time.monotonic()
        try:
            response = subprocess.run(list(map(str, argv)), cwd=cwd, env=env, text=True,
                                      capture_output=True, timeout=240)
        except subprocess.TimeoutExpired as exc:
            raise ValueError("Timeout during native workflow replay") from exc
        record(f"step-{r.count:03}.json", dict(argv=response.args, cwd=str(cwd), exit_code=response.returncode,
                stdout=response.stdout, stderr=response.stderr, duration_seconds=time.monotonic() - start))
        require(response.returncode == 0, f"{argv[0]} failed: " + (response.stdout + response.stderr)[-1300:])
        return response.stdout.strip()

    def git(*args):
        return call("git", "-c", "core.autocrlf=false", "-c", "user.name=SSOT",
                    "-c", "user.email=ssot@example.invalid", "-c", "commit.gpgsign=false", *args)

    call("git", "-c", "core.autocrlf=false", "clone", "--quiet", "--no-local", r.context["repo"], repo, cwd=base)
    generated = r.out / "work" / "ci-first.yml"
    caller = repo / ".github" / "workflows" / "ci.yml"
    caller.parent.mkdir(parents=True)
    shutil.copyfile(generated, caller)
    r.commands.append(caller.relative_to(r.out).as_posix())
    config = json.loads((repo / "gate.json").read_text(encoding="utf-8"))
    config["ci"] = {"workflow": caller.name, "ref": git("branch", "--show-current")}
    record("app/gate.json", config)
    git("add", ".")
    git("commit", "-qm", "Commit the generated caller")
    source = dict(repo=str(repo), commit=git("rev-parse", "HEAD"), tree=git("rev-parse", "HEAD^{tree}"))
    require(source["commit"] != r.context["commit"] and not git("status", "--porcelain"), "Expected new clean commit")
    declaration, _ = r.operation("discover", source)
    plan = declaration["plan"]
    require(plan["source"] == {k: source[k] for k in ("commit", "tree")}, "Stale workflow source")
    record("plan.json", plan)
    r.operation("verify_workflow", dict(source, plan=str(base / "plan.json"), workflow=str(caller)))
    selected = workflow_data(caller)["jobs"]["qualify"]["with"]["required_outcomes"]
    require(json.loads(selected) == ["test-cargo", "test-go", "test-node"], "Fixture test selection changed")
    r.operation("check_outcomes", dict(source, outcomes=selected))
    standard = r.binding["commands"]["discover"][0]
    require(plan["standard"] == dict(identity=digest(standard), revision=r.context["engine_sha"]), "Wrong pinned checker")
    record("home/floor.json", dict(cmd=[standard], sha256=[digest(standard)]))
    gate = r.context["gate"]
    call(gate, "standin", "install")
    result = json.loads(call(gate, "ci", repo, "--to", "compile", "--timeout", "200", "--json"))
    require(result["final"] == "pass" and result["commit"] == source["commit"] and result["tree"] == source["tree"],
            "Local compile did not pass for the caller commit")
    jobs = {job["workspace"]: job for job in result["results"]}
    require(set(jobs) == {"cargo", "go", "node"} and all(j["status"] == "pass" for j in jobs.values()),
            "Missing native build")
    qa, = result["go_qa"]
    logs = {}
    for adapter in jobs:
        if adapter == "go":
            step = qa
        else:
            step, = [s for s in jobs[adapter]["steps"] if s["name"] == "test:1"]
        require(step["status"] == "pass", "Required test did not pass for " + adapter)
        logs[adapter] = Path(step["log"]).read_text(encoding="utf-8", errors="replace")
    record("test-logs.json", logs)
    actions = [json.loads(line) for line in logs["go"].splitlines() if line.startswith("{")]
    require([e["Action"] for e in actions if e.get("Test") == "TestRequiredObservation"
             and e["Action"] != "output"] == ["run", "pass"], "Missing successful named Go test")
    require("test check_embedding ... ok" in logs["cargo"] and "1 passed; 0 failed" in logs["cargo"],
            "Missing successful Rust test")
    require("ok 1 - web product" in logs["node"] and "web-required-observation" in logs["node"],
            "Missing successful Node test")
    stored = json.loads(call(gate, "stored", repo, "--to", "compile"))
    require(stored["commit"] == source["commit"] and stored["class_a"] == "pass"
            and set(stored["workspaces"]) == set(jobs), "Missing stored outcome")
    products = {}
    for adapter, entry in stored["workspaces"].items():
        item, = entry["stored"]
        name = "product.exe" if os.name == "nt" and adapter != "node" else "product"
        product = Path(item["folder"]) / name
        require(item["sha256"] == {name: digest(product)} and not entry["not_stored"], "Incorrect stored digest")
        node, = [n for n in plan["nodes"] if n["id"] == "product-" + adapter]
        require(node["expected_outputs"] == [f"out/{adapter}/{name}"], "Plan differs from actual product")
        observed = product.read_text(encoding="utf-8").strip() if adapter == "node" else call(product)
        require(observed == {"node": "web", "cargo": "rust", "go": "go"}[adapter] + "-fixture-v1",
                "Wrong stored product contents")
        products[adapter] = dict(sha256=digest(product), observed=observed)
    require(not git("status", "--porcelain"), "Native replay touched the caller checkout")
    return dict(source=source, products=products, required_outcomes=json.loads(selected),
                hosted_dispatch=False, workflow_sha256=digest(caller))
