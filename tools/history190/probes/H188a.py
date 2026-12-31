from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if 'upper == "PATH"' not in text or "env[either" not in text:
    print("H188a: Windows Path/PATH spelling is not normalized")
    raise SystemExit(1)
