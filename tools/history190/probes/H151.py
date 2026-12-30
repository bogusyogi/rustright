from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path("qualification-gate/src/shared.go").read_text(encoding='utf-8')
require(("func fixedRoot()" in s or "func sharedRoot()" in s) and "GATE_CACHE_DIR" not in s, "H151: cache identity is caller-selectable")
