#!/usr/bin/env python3
"""Compose immutable-source requirements with executable test registries.

This is an explicit editing operation, never run automatically by acceptance.
It does not reseal the manifest or import any test result as a pass.
"""
import importlib.util
import json
from pathlib import Path
import subprocess
import sys


def load_definitions(path, name):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module.case_definitions()


def main():
    root = Path(__file__).resolve().parents[1]
    subprocess.run([sys.executable, str(root / "catalogue/build_catalogue.py")], cwd=root, check=True)
    path = root / "catalogue/requirements.json"
    catalogue = json.loads(path.read_text(encoding="utf-8"))
    groups = {g["id"]: g for g in catalogue["groups"]}
    existing = {c["id"] for c in catalogue["cases"]}
    registries = [("controls/policy_journey.py", "policy_definitions"),
                  ("suite/registry.py", "runtime_definitions"),
                  ("target/run_target.py", "target_definitions")]
    if (root / "transport/run_transport.py").is_file():
        registries.append(("transport/run_transport.py", "transport_definitions"))
    for filename, name in registries:
        cases = load_definitions(root / filename, name)
        local_ids = {c["id"] for c in cases}
        for case in cases:
            if case["id"] in existing:
                raise ValueError("Duplicate test ID: " + case["id"])
            existing.add(case["id"])
            group = groups[case["group_id"]]
            case.setdefault("family_id", group["family_id"])
            case.setdefault("execution_kind", "target-contract" if name == "target_definitions" else "transport-contract" if name == "transport_definitions" else "journey")
            case.setdefault("evidence_status", "not_run")
            case.setdefault("record_ids", group["record_ids"])
            if case.get("paired_positive"):
                case["paired_case_id"] = case["paired_positive"]
            elif case["id"].endswith(("-P", "-N")):
                other = case["id"][:-1] + ("N" if case["polarity"] == "positive" else "P")
                if other in local_ids: case["paired_case_id"] = other
            case.setdefault("qualification_limit", "Only the explicitly named checkpoint; the complete group/native/distribution contract remains separate.")
            catalogue["cases"].append(case)
            group.setdefault("executable_variant_case_ids", []).append(case["id"])
            for record in catalogue["records"]:
                if record["id"] in case.get("record_ids", []):
                    record.setdefault("related_executable_case_ids", []).append(case["id"])
                    record["case_ids"].append(case["id"])
        print(filename, len(cases), "executable checkpoints")
    catalogue["metadata"]["executable_checkpoint_count"] = sum(c.get("implementation", {}).get("status") == "implemented" for c in catalogue["cases"])
    catalogue["metadata"]["historical_contract_design_count"] = 186
    catalogue["metadata"]["delivery_note"] = "Source traceability, written assertions, runtime observations and full qualification are separate. Passing a narrow checkpoint never certifies its entire parent group."
    catalogue["metadata"]["all_control_count"] = len(catalogue["cases"])
    path.write_text(json.dumps(catalogue, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print("Catalogue rebuilt. Inspect the change, then explicitly reseal using tools/verify_pack.py --seal.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
