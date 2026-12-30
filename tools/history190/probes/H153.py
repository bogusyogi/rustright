from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
text="".join(p.read_text(encoding='utf-8') for p in Path("qualification-gate/src/e2e").glob("*_test.go"))
cfg=Path(".gate.toml").read_text(encoding='utf-8')
require(("timeout=58m" in cfg or '"--timeout", "600"' in text) and '"--timeout", "60"' not in text, "H153: E2E queue timeout is still a speed limit")
