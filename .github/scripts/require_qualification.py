"""Refuse a release unless GitHub holds a green full run of Gate's qualification for this commit (26 December 2026).

Run from the checkout of the commit: `python3 .github/scripts/require_qualification.py <sha> --repo <owner/name>`.
A run that .github/qualify.json made partial ends red and never counts, and a commit with that file is refused.
"""
import json
import os
import re
import subprocess
import sys

WORKFLOW = "consolidated-gate-qualification.yml"


class Refused(Exception):
    pass


def green_runs(repo, sha, gh=subprocess.run):
    path = f"repos/{repo}/actions/workflows/{WORKFLOW}/runs?head_sha={sha}&per_page=100"
    reply = gh(["gh", "api", "--method", "GET", path], text=True, capture_output=True, timeout=60)
    if reply.returncode:
        raise Refused(f"could not read the runs of {WORKFLOW} on GitHub: {reply.stderr.strip()[-300:]}")
    try:
        runs = json.loads(reply.stdout)["workflow_runs"]
    except (ValueError, KeyError, TypeError):
        raise Refused(f"GitHub's answer for the runs of {WORKFLOW} names no workflow_runs")
    return [run for run in runs
            if run.get("head_sha") == sha and run.get("status") == "completed" and run.get("conclusion") == "success"]


def require(repo, sha, root="."):
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise Refused(f"{sha!r} is not a commit")
    if os.path.exists(os.path.join(root, ".github", "qualify.json")):
        raise Refused(f"{sha} has .github/qualify.json: its run is partial by design and never passes")
    runs = green_runs(repo, sha)
    if not runs:
        raise Refused(f"no green run of {WORKFLOW} for {sha} on {repo}: run it on this commit and release after it ends green")
    return runs[0]["id"]


def main(argv):
    if len(argv) != 4 or argv[2] != "--repo":
        print("usage: require_qualification.py <sha> --repo <owner/name>", file=sys.stderr)
        return 2
    try:
        run = require(argv[3], argv[1])
    except Refused as refusal:
        print(f"release refused: {refusal}", file=sys.stderr)
        return 1
    print(f"green qualification run {run} for {argv[1]}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
