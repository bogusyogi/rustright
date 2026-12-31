from pathlib import Path

text = Path("qualification-gate/src/cli.go").read_text(encoding='utf-8')
if 'out["status"] = either(code == exitOK, "pass", "not-stored")' not in text:
    print("H054a: stored whole-answer status is missing")
    raise SystemExit(1)
