from pathlib import Path

text = Path(".gate.toml").read_text(encoding="utf-8")
if "-count=1" not in text:
    print("H179a: qualification e2e tests remain Go-cacheable across Gate changes")
    raise SystemExit(1)
