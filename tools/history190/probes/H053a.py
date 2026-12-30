from pathlib import Path

folder = Path("qualification-gate/src/folder.go").read_text(encoding='utf-8')
broker = Path("qualification-gate/src/broker.go").read_text(encoding='utf-8')
if 'stepsFile = stepsOf(id)' not in folder or 'remove(stepsOf(str(h.rec, "run_id")))' not in folder or 'liveRuns("asked")' not in broker:
    print("H053a: killed-run orphan-step cleanup contract is missing")
    raise SystemExit(1)
