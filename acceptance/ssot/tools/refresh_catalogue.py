#!/usr/bin/env python3
"""Compose immutable-source requirements with executable test registries.

This is an explicit editing operation, never run automatically by acceptance.
It does not reseal the manifest or import any test result as a pass.
"""

import json
from pathlib import Path
import subprocess
import sys


def main():
    root = Path(__file__).resolve().parents[1]
    subprocess.run([sys.executable, str(root / "catalogue/build_catalogue.py")], cwd=root, check=True)
    path = root / "catalogue/requirements.json"
    catalogue = json.loads(path.read_text(encoding="utf-8"))
    sys.path.insert(0, str(root / "tools"))
    sys.path.insert(0, str(root / "catalogue"))
    sys.path.insert(0, str(root / "consumers"))
    from compose_registry import compose_registries
    compose_registries(catalogue, root, [
        "controls/policy_journey.py", "suite/registry.py", "target/run_target.py",
        "transport/run_transport.py", "history/run_history.py", "history/run_go.py", "upstream/run_upstream.py",
        "catalogue/evidence_cli.py", "hosted/run_hosted.py", "consumers/registry.py", "consumers/generation.py",
    ])
    sys.path.insert(0, str(root / "history"))
    from run_go import source_hashes
    (root / "history/go_sources.json").write_text(json.dumps(source_hashes(), indent=2) + "\n", encoding="utf-8")
    from bindings import bind
    bind(catalogue)
    checkpoint = json.loads((root / "catalogue/checkpoint.json").read_text(encoding="utf-8"))
    if set(checkpoint["cases"]) - {c["id"] for c in catalogue["cases"]}:
        raise ValueError("An original checkpoint control was lost")
    for case in catalogue["cases"]:
        if case["id"] in checkpoint["cases"]:
            case["checkpoint_status"] = checkpoint["cases"][case["id"]]
    catalogue["metadata"]["checkpoint"] = {k: v for k, v in checkpoint.items() if k != "cases"}
    catalogue["metadata"]["as_of_date"] = catalogue["metadata"]["review_date"]
    catalogue["metadata"]["delivery_note"] = "Source traceability, written assertions, runtime observations and full qualification are separate. Passing a narrow checkpoint never certifies its entire parent group."
    catalogue["metadata"]["all_control_count"] = len(catalogue["cases"])
    verification = root / "catalogue/catalogue-verification.json"
    info = json.loads(verification.read_text(encoding="utf-8"))
    info["checks"]["historical_controls_have_opposite_control"] = info["checks"].pop("all_cases_have_opposite_control")
    info["counts"].update({key: catalogue["metadata"][key] for key in (
        "cases", "positive_cases", "negative_cases", "implementation_counts", "composite_count")})
    verification.write_text(json.dumps(info, indent=2) + "\n", encoding="utf-8")
    path.write_text(json.dumps(catalogue, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print("Catalogue rebuilt. Inspect the change, then explicitly reseal using tools/verify_pack.py --seal.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
