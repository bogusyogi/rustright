"""Check per-app release dependencies with RightKit's production plan verifier."""
from copy import deepcopy
from hashlib import sha256
import json

from consumer_support import Blocked
from generation import REQUIRED, _generate, _stage_errors, _steps

ORDER = "RK-RELEASE-ORDER-P"
CYCLE = "RK-RELEASE-CYCLE-N"
MISSING = "RK-RELEASE-QA-REQUIRED-N"


def extra_cases():
    return [
        dict(id=cid, group_id="H05", family_id="T9", record_ids=["L46", "L188", "L201"],
             polarity="positive" if cid == ORDER else "negative",
             title=title, action=title, expected=expected,
             setup="Read the exact RightKit checkout with both desktop and engine QA suites.",
             oracle="Independent prerequisite lists, the public steps verifier, and the exact plan digest and diagnostic.",
             execution_kind="consumer-journey", platforms=["linux", "macos", "windows"],
             implementation=dict(status="implemented", file="consumers/order.py",
                                 function="journey_order", test_ids=[cid]),
             qualification_limit="Plan validation only. The release journey separately executes packaging and installed QA.")
        for cid, title, expected in [
            (ORDER, "Check package, installed-QA and publication dependencies for both apps",
             "The package is available before every required installed suite. Publication requires all suites."),
            (CYCLE, "Make packaging depend on the installed test that consumes the package",
             "The verifier refuses the specific cycle and identifies the app, package and required suite."),
            (MISSING, "Remove the installed suite from publication prerequisites only",
             "The verifier rejects publication without its specific required installed suite."),
        ]
    ]


def journey_order(r):
    # Reuse the pristine generated document when running the whole pack. The
    # production verifier always regenerates from the current clean checkout.
    source = r.out.parent / "seam/plan.json"
    if source.is_file():
        path = source
        doc = json.loads(source.read_bytes())
        r.logs.append(path.relative_to(r.out.parent).as_posix())
    else:
        doc, info = _generate(r)
        if doc is None:
            r.check(ORDER, False, info)
            raise Blocked("Could not generate the committed RightKit qualification plan")
        path = r.out / "plan.json"
    data = path.read_bytes()
    verified = _steps(r, "verify", path)
    receipt = json.loads(verified.stdout) if verified.returncode == 0 else {}
    expected = []
    for folder, app, suite in zip(("desktop-app-template", "e2e-app"), ("rightapp", "rke2e"), REQUIRED):
        expected.append(dict(app=app, config=folder + "/right-release.config.json",
                             prerequisites={"package": [], suite: ["package"],
                                            "publication": ["package", suite]}))
    errors = _stage_errors(r, doc)
    valid = (not errors and doc["source"]["commit"] == r.pin and doc.get("releaseOrder") == expected
             and path.read_bytes() == data and verified.returncode == 0
             and receipt == dict(verified=True, sha256=sha256(data).hexdigest(),
                                  source=doc["source"], platform=doc["platform"],
                                  stages=[s["id"] for s in doc["stages"]]))
    r.check(ORDER, valid, dict(receipt=receipt, order=doc.get("releaseOrder"),
                               errors=errors, stderr=verified.stderr))
    if not valid:
        raise Blocked("The full package and installed-QA plan must pass before either mutation")

    for cid, app in ((CYCLE, 0), (MISSING, 1)):
        altered = deepcopy(doc)
        group = altered["releaseOrder"][app]
        edges = group["prerequisites"]
        config, suite = group["config"], REQUIRED[app]
        if cid == CYCLE:
            edges["package"].append(suite)
            message = "release dependency cycle in " + config + ": package -> " + suite + " -> package"
        else:
            edges["publication"].remove(suite)
            message = "missing release prerequisite in " + config + ": publication requires " + suite
        fault = r.out / (cid + ".json")
        body = (json.dumps(altered, indent=2) + "\n").encode("utf-8")
        fault.write_bytes(body)
        r.logs.append(fault.relative_to(r.out.parent).as_posix())
        rejected = _steps(r, "verify", fault)
        expected_message = "right-release steps: " + message
        observed = rejected.stderr.strip()
        refused = (rejected.returncode == 2 and observed == expected_message
                   and not rejected.stdout.strip() and fault.read_bytes() == body
                   and path.read_bytes() == data)
        r.check(cid, refused, dict(exit_code=rejected.returncode, diagnostic=observed,
                                   sha256=sha256(body).hexdigest(), changed=group))
        r.rows[cid].update(baseline_passed=True, expected_refusal=expected_message, observed_refusal=observed)
