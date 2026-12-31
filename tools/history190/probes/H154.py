from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path("qualification-gate/src/proc_unix.go").read_text(encoding='utf-8')
require("func (t *procTree) start(c *exec.Cmd) error { return c.Start() }" in s, "H154: compile priority remains lowered")
