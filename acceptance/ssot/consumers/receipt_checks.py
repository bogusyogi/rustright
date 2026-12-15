"""Exercise RightKit's promotion component with signed test receipts, never an installed-app claim."""
import re

from consumer_support import Blocked


def extra_cases():
    ids = ["RK-RECEIPT-P", "RK-RECEIPT-N"]
    names = ["Admit a signed receipt for the exact sealed files and preserve the mobile store path",
             "Refuse missing, failed, stale and package-mismatched installed QA before publication"]
    return [dict(id=cid, polarity=pol, group_id="A07", execution_kind="evidence-validator",
                 runtime_qualification=False, synthetic_inputs=True, title=title, action=title, expected=title,
                 record_ids=["L29", "L104", "L146", "L169"], platforms=["windows", "macos", "linux"],
                 setup="Use RightKit's signed desktop receipt fixtures and a throwaway Git checkout.",
                 paired_case_id=ids[1-i], oracle="Require every named TAP assertion, zero skipped and a clean exit.",
                 qualification_limit="Admission component only. No application installed or publisher contacted.",
                 implementation=dict(status="implemented", file="consumers/receipt_checks.py",
                                     function="journey_receipts", test_ids=[cid]))
            for i, (cid, pol, title) in enumerate(zip(ids, ("positive", "negative"), names))]


def journey_receipts(r):
    test = r.root / "packages/release/required-installed-qa.test.mjs"
    if not test.is_file():
        raise Blocked("RightKit lacks the required-installed-qa companion tests")
    result = r.run(["node", "--test", "--test-isolation=none", "--test-reporter=tap", test])
    passed = re.findall(r"^ok \d+ - (.+)$", result.stdout, re.M)
    positives = ["matching installed QA permits publication on " + key for key in ("mac", "win")]
    positives.append("mobile qualification stays on the store track")
    negatives = ["installed QA is mandatory for desktop publication on " + key for key in ("mac", "win")]
    baseline = all(passed.count(name) == 1 for name in positives)
    r.check("RK-RECEIPT-P", baseline, passed)
    if not baseline:
        raise Blocked("Matching receipt was not admitted or mobile exemption failed")
    r.check("RK-RECEIPT-N", result.returncode == 0 and sorted(passed) == sorted(positives + negatives)
            and all("# " + count in result.stdout.splitlines() for count in
                    ("tests 5", "pass 5", "fail 0", "skipped 0", "todo 0", "cancelled 0")), passed)
