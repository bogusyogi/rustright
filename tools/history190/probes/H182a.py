from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if "t.Failed()" not in text or 'filepath.Join(b.home, "jobs", "*", "*.log")' not in text:
    print("H182a: failed e2e steps do not print their logs")
    raise SystemExit(1)
