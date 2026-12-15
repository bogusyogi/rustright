#!/usr/bin/env python3
"""Run the independent real-process acceptance journeys.

No network, tool installation, publication, deployment or production changes.
The supplied candidate is invoked as a subprocess in owned fixture directories.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
import json
from pathlib import Path
import sys
import traceback

from harness import Run
from journeys import JOURNEYS
from native import native_reuse


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--gate", required=True, help="Absolute path to the actual candidate gate executable")
    parser.add_argument("--candidate-commit", required=True, help="Full source revision; caller claim recorded separately from measured binary hash")
    parser.add_argument("--go", help="Real Go compiler executable; required Go cases are BLOCKED if absent")
    parser.add_argument("--out", required=True, help="New, nonexistent result directory; old results are never overwritten")
    parser.add_argument("--parallel", type=int, default=2, choices=range(1, 9), help="Independent fixture journeys in parallel (default 2)")
    parser.add_argument("--native", action="store_true", help="Select real Rust journey; missing prerequisites are BLOCKED, not skipped")
    parser.add_argument("--suite-digest", default="", help="Exact frozen pack digest supplied by the pack checker")
    args = parser.parse_args()
    run = Run(args)
    with ThreadPoolExecutor(max_workers=args.parallel) as pool:
        futures = {pool.submit(fn, run): fn.__name__ for fn in [*JOURNEYS, native_reuse]}
        for future in as_completed(futures):
            name = futures[future]
            try:
                future.result()
            except Exception as exc:
                path = run.root / (name + "-harness-error.txt")
                path.write_text(traceback.format_exc())
                run.add("R-" + name, "A05", "negative", "fail", "Journey could not reach its contract", str(exc), [str(path.relative_to(run.root))], "harness-error")
    result = run.finish()
    print(json.dumps({"status": result["status"], "counts": result["counts"], "results": str(run.root / "results.json")}, indent=2))
    return 1 if result["status"] == "fail" else 2 if result["status"] == "incomplete" else 0


if __name__ == "__main__":
    sys.exit(main())
