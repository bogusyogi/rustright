from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if 'recorded("cache")' not in text and "func fixedRoot" not in text:
    print("H177a: cache root is not machine-recorded")
    raise SystemExit(1)
