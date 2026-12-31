from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path("qualification-gate/src/detach.go").read_text(encoding='utf-8')
require("func detachRun" in s and ("gitLine(pathArg(a.pos)" in s or "requestedCommit(a)" in s), "H158: detached run lifecycle is not retained")
