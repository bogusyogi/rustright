from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if "func (l *OsLock) inTurn" not in text or ".queue" not in text:
    print("H176a: compile lane lacks FIFO ticket admission")
    raise SystemExit(1)
