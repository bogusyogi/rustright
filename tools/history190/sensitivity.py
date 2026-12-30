"""Exercise parent-pass probes against isolated faults. No historical credit."""
import argparse
import concurrent.futures
import csv
import hashlib
import json
from pathlib import Path
import sys
import tempfile

from replay import BASE, HERE, HOST, export, gate, probe_file

REVISION = "e2509bff08bdc8a4a36cb553c69633914ccd19b6"
FOLDER = HERE / "behavior"


def run(repo, out, case, mutation):
    key = case["id"]
    probe = probe_file(FOLDER, case, "current")
    with tempfile.TemporaryDirectory(dir=BASE, prefix="rr-sensitivity-") as tmp:
        root = Path(tmp)
        export(repo, REVISION, root, True)
        path = root / mutation["path"]
        source = path.read_text(encoding="utf-8")
        if source.count(mutation["before"]) != 1:
            raise ValueError(key + " mutation anchor changed")
        path.write_text(source.replace(mutation["before"], mutation["after"]), encoding="utf-8")
        code, output, job, log = gate(root, [(key, probe)])
        (out / (key + ".log")).write_text(output + log, encoding="utf-8")
        message = key + ":" if key != "H139" else "non-compiling fixture did not finish under lane hold: "
        line = next((s.strip() for s in log.splitlines()
                     if "history_" + key.lower() + "_test.go:" in s and message in s), "")
        caught = bool(code == 1 and job and line and "--- FAIL: Test" + key + " " in log
                      and (key != "H139" or "status:pass" in line)
                      and "panic:" not in log and "timed out" not in log)
        result = dict(id=key, host=HOST, revision=REVISION, job=job,
                      state="detected" if caught else "unconfirmed",
                      probe=hashlib.sha256(probe.read_bytes()).hexdigest(),
                      mutation=hashlib.sha256(json.dumps(mutation, sort_keys=True).encode()).hexdigest())
        (out / (key + ".json")).write_text(json.dumps(result), encoding="utf-8")
        print(key, HOST, result["state"], job, line[:120], flush=True)
        return caught


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=Path.cwd())
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--only", nargs="+")
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    mutations = json.loads((FOLDER / "mutations.json").read_text(encoding="utf-8"))
    with (FOLDER / "cases.csv").open(encoding="utf-8") as f:
        cases = {r["id"]: r for r in csv.DictReader(f) if r["classification"] == "parent-pass"}
    if cases.keys() != mutations.keys():
        raise ValueError("one mutation per parent-pass control required")
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        jobs = [pool.submit(run, args.repo, args.out, cases[k], mutations[k])
                for k in args.only or sorted(cases) if cases[k]["platform"] in ("any", sys.platform)]
        return int(not jobs or not all([f.result() for f in jobs]))


if __name__ == "__main__":
    sys.exit(main())
