from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s="".join(p.read_text(encoding='utf-8') for p in Path("qualification-gate/src/e2e").rglob("*_test.go"))
require("D-build" in s and "cancel" in s.lower(), "H152: cancelled queued run cannot be asked again")
