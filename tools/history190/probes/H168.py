from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path("qualification-gate/src/broker.go").read_text(encoding='utf-8')
require("holdFolder(" in s, "H168: caller folder is not held during execution")
