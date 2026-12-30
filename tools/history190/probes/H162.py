from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path(".gate.toml").read_text(encoding='utf-8')
require("-count=1" in s and "gate stores results itself" in s, "H162: Go test result cache can hide Gate source changes")
