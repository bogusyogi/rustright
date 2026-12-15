"""Check the immutable RustRight gate-start record before running app code."""
import json
import os
from pathlib import Path
import re
import subprocess
import time


def require(value, message):
    if not value:
        raise ValueError(message)


def get(path):
    reply = subprocess.run(["gh", "api", "--method", "GET", path],
                           text=True, capture_output=True, timeout=20)
    if reply.returncode:
        raise RuntimeError("Could not read the GitHub gate-start object")
    return json.loads(reply.stdout)


def check(env, read=get, pause=time.sleep):
    request = env["REQUEST_ID"]
    require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}", request) and ".." not in request
            and not request.endswith((".", ".lock")), "Invalid gate request")
    repo = env["GITHUB_REPOSITORY"]
    require(env["GITHUB_EVENT_NAME"] == "workflow_dispatch" and env["GITHUB_RUN_ATTEMPT"] == "1",
            "Expected original gate dispatch")
    require(env["GITHUB_SHA"] == env["EXPECTED_SHA"], "Dispatch has the wrong commit")
    require(all(re.fullmatch(r"[a-f0-9]{40}", env[key]) for key in ("EXPECTED_SHA", "EXPECTED_TREE", "ENGINE_SHA")),
            "Full Git object IDs are required")
    caller = env["GITHUB_WORKFLOW_REF"]
    prefix = repo + "/.github/workflows/"
    suffix = "@" + env["GITHUB_REF"]
    require(caller.startswith(prefix) and caller.endswith(suffix), "Caller repository or ref mismatch")
    name = caller[len(prefix):-len(suffix)]
    require(re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9._-]*\.ya?ml", name), "Invalid caller filename")
    expected = {"schema": "rightkit.gate-start/1", "repo": repo,
                "workflow": ".github/workflows/" + name, "ref": env["GITHUB_REF"],
                "sha": env["EXPECTED_SHA"], "tree": env["EXPECTED_TREE"], "request_id": request,
                "run": {"id": int(env["GITHUB_RUN_ID"]), "attempt": 1}}
    base = "repos/" + repo + "/git/"
    ref = "rightkit-gate-starts/" + request
    # The dispatch API returns a run ID before the gate can write its binding.
    for attempt in range(12):
        try:
            pointer = read(base + "ref/" + ref)
            break
        except RuntimeError:
            if attempt == 11:
                raise
            pause(5)
    target = pointer["object"]
    require(pointer["ref"] == "refs/" + ref and target["type"] == "commit"
            and re.fullmatch("[a-f0-9]{40}", target["sha"]), "Wrong binding ref")
    record = read(base + "commits/" + target["sha"])
    require(record["sha"] == target["sha"] and record["tree"]["sha"] == expected["tree"]
            and record["parents"] == [], "Wrong binding commit or tree")
    actual = json.loads(record["message"])
    require(actual == expected and type(actual["run"]["id"]) is int and type(actual["run"]["attempt"]) is int,
            "The gate-start record does not bind this run to this source")
    return name


if __name__ == "__main__":
    caller_name = check(os.environ)
    # Only the restricted basename is passed to the next step.
    with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as stream:
        print("caller=" + caller_name, file=stream)
