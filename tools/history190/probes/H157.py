from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path("qualification-gate/src/folder.go").read_text(encoding='utf-8')
require("same-build:" in s and "func (h *folderHold) claimBuild" in s, "H157: duplicate build admission is not refused")
