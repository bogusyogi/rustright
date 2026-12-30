from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if "crateCount" not in text or not ("crateLine" in text or "compiler-artifact" in text):
    print("H174a: Cargo built/reused telemetry is missing")
    raise SystemExit(1)
