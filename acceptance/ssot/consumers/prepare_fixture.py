#!/usr/bin/env python3
"""Materialize the canonical CI-only child on an isolated local branch. Never push or dispatch."""
import argparse
import json
from pathlib import Path
import subprocess

from prepare_pair import git, PIN

VERIFY = r"""
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { verifyLiveFixtureFiles } from './scripts/ci/gate-live-ci-only.mjs';
import { GATE_COMMIT } from './packages/release/gate/gate-pin.mjs';

const [cwd, head, metadata] = process.argv.slice(1);
const info = JSON.parse(metadata);
assert.equal(GATE_COMMIT, info.rustright_commit);
const read = (...args) => execFileSync('git', args, {cwd, windowsHide:true});
const rows = read('ls-tree', '-rz', head).toString().split('\0').filter(Boolean);
const files = new Map();
for (const row of rows) {
  const hit = /^100644 blob ([0-9a-f]{40})\t(.+)$/.exec(row);
  assert.ok(hit, row);
  files.set(hit[2], read('cat-file', 'blob', hit[1]));
}
assert.equal(files.size, rows.length);
console.log(verifyLiveFixtureFiles(files, info));
"""


def prepare_fixture(pair, destination):
    if destination.exists():
        raise ValueError("Choose a new fixture directory")
    engine = git(Path(__file__).parent, "rev-parse", "HEAD")
    commit = git(pair, "rev-parse", "HEAD")
    if git(pair, "rev-parse", "HEAD^") != PIN or git(pair, "status", "--porcelain"):
        raise ValueError("Expect the clean, paired RightKit commit directly above the audited baseline")
    ref = "qualification/live-ci-only-" + commit[:16]
    info = dict(schema="rightkit.gate-live-ci-fixture/1", repository="bogusyogi/rightkit",
                rightkit_commit=commit, rustright_commit=engine, ref=ref)
    subprocess.run(["node", "scripts/ci/gate-live-ci-only.mjs", "materialize", destination,
                    commit, engine, ref], cwd=pair, stdout=subprocess.PIPE, check=True, timeout=60)
    git(destination, "init", "--quiet", "--initial-branch", ref)
    git(destination, "config", "core.autocrlf", "false")
    git(destination, "add", "--force", "--", ".")
    date = git(pair, "show", "-s", "--format=%cI", commit)
    env = {}
    for role in ("AUTHOR", "COMMITTER"):
        env[f"GIT_{role}_NAME"] = "RustRight qualification"
        env[f"GIT_{role}_EMAIL"] = "acceptance@invalid.example"
        env[f"GIT_{role}_DATE"] = date
    git(destination, "commit", "-qm", "Bind the CI-only acceptance fixture to " + commit + " (#2382)", **env)
    head = git(destination, "rev-parse", "HEAD")
    count = subprocess.check_output(["node", "--input-type=module", "-e", VERIFY, destination,
                                     head, json.dumps(info)], cwd=pair, text=True, timeout=90)
    return dict(**info, fixture_commit=head, fixture_tree=git(destination, "rev-parse", "HEAD^{tree}"),
                verified_files=int(count))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("pair", type=Path)
    parser.add_argument("destination", type=Path)
    args = parser.parse_args()
    print(json.dumps(prepare_fixture(args.pair.resolve(strict=True), args.destination.resolve())))
