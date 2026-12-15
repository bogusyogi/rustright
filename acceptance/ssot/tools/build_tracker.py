#!/usr/bin/env python3
"""Embed the audited catalogue and run reports into one offline HTML tracker.

No remote assets or requests are needed. Imported run reports are evidence
records, not authenticated attestations; the UI says that explicitly.
"""
from __future__ import annotations
import argparse
import hashlib
import json
from pathlib import Path


def read_json(path: Path):
    return json.loads(path.read_text(encoding="utf-8"))


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--catalogue", type=Path, required=True)
    parser.add_argument("--results", type=Path, action="append", default=[])
    parser.add_argument("--apps", type=Path)
    parser.add_argument("--suite-digest", help="Expected complete executable-suite SHA256; measured automatically when omitted")
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    catalogue_raw = args.catalogue.read_bytes()
    catalogue = json.loads(catalogue_raw)
    if catalogue.get("schema", catalogue.get("metadata", {}).get("schema")) != "rustright.acceptance-catalogue/1":
        raise SystemExit("unsupported catalogue schema")
    for key in ("records", "groups", "cases", "families"):
        if not isinstance(catalogue.get(key), list):
            raise SystemExit(f"catalogue.{key} must be an array")
    ids = [r.get("id") for r in catalogue["records"]]
    if len(ids) != len(set(ids)) or not all(isinstance(i, str) and i for i in ids):
        raise SystemExit("record IDs must be unique nonempty strings")
    case_ids = [r.get("id") for r in catalogue["cases"]]
    if len(case_ids) != len(set(case_ids)):
        raise SystemExit("case IDs must be unique")
    digest = hashlib.sha256(catalogue_raw).hexdigest()
    from packlib import suite_digest as measured_suite_digest
    suite_digest = args.suite_digest or measured_suite_digest(Path(__file__).resolve().parents[1])
    if not isinstance(suite_digest, str) or len(suite_digest) != 64 or any(c not in "0123456789abcdefABCDEF" for c in suite_digest):
        raise SystemExit("suite digest must be a 64-character SHA256 hex string")
    payload = {
        "catalogue": catalogue,
        "runs": [read_json(path) for path in args.results],
        "coverage_review": read_json(Path(__file__).resolve().parents[1] / "coverage-audit/design-bindings.json") if (Path(__file__).resolve().parents[1] / "coverage-audit/design-bindings.json").is_file() else {},
        "apps": read_json(args.apps) if args.apps else {"rows": []},
        "build": {
            "catalogue_sha256": digest,
            "suite_digest": suite_digest.lower(),
            "source_date": catalogue.get("metadata", {}).get("as_of_date", "2026-12-14"),
            "schema": "rustright.acceptance-tracker/1",
        },
    }
    template = Path(__file__).resolve().parents[1] / "tracker.template.html"
    text = template.read_text(encoding="utf-8")
    token = "__TRACKER_DATA_JSON__"
    if text.count(token) != 1:
        raise SystemExit("template must contain exactly one data placeholder")
    # JSON inside a script element must not contain a literal closing tag.
    data = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    data = data.replace("<", "\\u003c").replace(">", "\\u003e").replace("&", "\\u0026").replace("\u2028", "\\u2028").replace("\u2029", "\\u2029")
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(text.replace(token, data), encoding="utf-8")
    print(json.dumps({"output": str(args.out.resolve()), "records": len(ids), "groups": len(catalogue["groups"]), "cases": len(case_ids), "runs": len(args.results), "suite_digest": suite_digest.lower(), "html_sha256": hashlib.sha256(args.out.read_bytes()).hexdigest()}))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
