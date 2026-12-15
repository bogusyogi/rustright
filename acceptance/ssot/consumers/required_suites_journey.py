#!/usr/bin/env python3
"""Run the same seven pinned RightKit checks as the coordinated consumer lane."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path

from consumer_support import Blocked, Journey
from generation import BINDING, REQUIRED, SEAMS, case_definitions, journey_seam


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, type=Path)
    parser.add_argument("--candidate-sha", required=True)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--binding", default=BINDING, type=Path)
    parser.add_argument("--timeout", type=int, default=180)
    args = parser.parse_args()
    if args.binding.read_bytes() != BINDING.read_bytes():
        parser.error("Only the reviewed production binding is accepted")
    args.rightkit = args.repo.resolve()
    args.out = args.out.resolve()
    if args.out.is_relative_to(args.rightkit):
        parser.error("Use a new evidence directory outside the RightKit checkout")
    args.out.mkdir(parents=True, exist_ok=False)
    args.gate = args.standard = args.candidate_commit = None
    args.native = False
    args.rightkit_commit = args.candidate_sha
    cases = {row["id"]: row for row in case_definitions() if row["id"] in SEAMS}
    rows = {}
    runner = Journey(args, "seam", cases, rows)
    runner.timeout = args.timeout
    try:
        journey_seam(runner)
    except Blocked as exc:
        for cid in cases:
            if cid not in rows:
                runner.block(cid, str(exc))
    except Exception as exc:
        for cid in cases:
            if cid not in rows:
                runner.check(cid, False, f"{type(exc).__name__}: {exc}")
    counts = {s: sum(r["status"] == s for r in rows.values()) for s in ("pass", "fail", "blocked")}
    report = dict(schema="rustright.consumer-seam-journey/1", candidate=args.rightkit_commit,
                  repository=str(args.rightkit), binding_sha256=hashlib.sha256(BINDING.read_bytes()).hexdigest(),
                  finished_at=datetime.now(timezone.utc).isoformat(), required_suite_ids=REQUIRED,
                  scope="Source-bound qualification planning and verification only",
                  checks=[dict(id=cid, **rows[cid]) for cid in cases], counts=counts)
    (args.out / "results.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(counts))
    return 1 if counts["fail"] else 2 if counts["blocked"] else 0


if __name__ == "__main__":
    raise SystemExit(main())
