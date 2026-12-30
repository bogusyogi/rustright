from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if "all preflights run beside the build and each other" not in text and "func checkCopy" not in text:
    print("H170a: preflight copies do not permit concurrent independent runs")
    raise SystemExit(1)
