from pathlib import Path

path = Path("qualification-gate/src/dispatch.go")
text = path.read_text(encoding="utf-8") if path.exists() else ""
if "--points-at" not in text or "cfg.CI.Ref" not in text:
    print("H186a: CI dispatch does not select validated branch ref")
    raise SystemExit(1)
