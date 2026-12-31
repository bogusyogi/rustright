from pathlib import Path
def require(ok,msg):
    if not ok: print(msg); raise SystemExit(1)
s=Path("qualification-gate/src/shared.go").read_text(encoding='utf-8')
h=Path("qualification-gate/src/e2e/harness_test.go").read_text(encoding='utf-8')
require("sharedRoot = fixedRoot" in s and "GATE_TEST_ACCOUNT" not in h, "H150: E2E fixtures do not use machine lane")
