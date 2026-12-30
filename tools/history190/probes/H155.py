from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
text="".join(p.read_text(encoding='utf-8') for p in Path("qualification-gate/src").rglob("*_test.go"))
require("other-profile" in text and "gate stored from another profile" in text, "H155: profile identity has no shared-state witness")
