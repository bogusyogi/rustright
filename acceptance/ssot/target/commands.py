"""Construct argv against the candidate checker and the selected consumer."""
from pathlib import Path


def binding(standard, rightkit=None, rightkit_commit=None):
    here = Path(__file__).resolve().parent
    commands = {"prepare_plan_fixture": ["{python}", str(here / "prepare_plan.py"), "{repo}"]}
    for operation, verb, arguments in [
        ("discover", "plan", []),
        ("validate_plan", "verify-plan", ["{plan}"]),
        ("generate_workflow", "generate-workflow", ["{plan}", "{workflow}"]),
        ("verify_workflow", "verify-workflow", ["{plan}", "{workflow}"]),
        ("check_outcomes", "check-outcomes", ["{outcomes}"]),
    ]:
        commands[operation] = [str(standard), verb, "{repo}", "{commit}", *arguments]
    if rightkit and rightkit_commit:
        driver = str(here / "release.py")
        commands.update({
            "prepare_fixture": ["{python}", driver, "prepare", "--repo", "{repo}"],
            "release_scenario": ["{python}", driver, "run", "--scenario", "{scenario}",
                                 "--standard", str(standard), "--rightkit", str(rightkit.resolve()),
                                 "--rightkit-commit", rightkit_commit, "--candidate-commit", "{engine_sha}"],
        })
    return {"schema": "rustright.target-binding/1", "status": "bound", "timeout_seconds": 180,
            "commands": commands}
