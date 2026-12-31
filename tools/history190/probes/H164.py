from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path("qualification-gate/src/folder.go").read_text(encoding='utf-8')
t=Path("qualification-gate/src/stages.go").read_text(encoding='utf-8')
require("mainFolder(" in s and ("worktree: builds run only in the main checkout" in t or "worktree: builds run only in the main checkout" in s), "H164: linked worktree can build")
