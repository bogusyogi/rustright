from pathlib import Path

broker = Path("qualification-gate/src/broker.go").read_text(encoding="utf-8")
if ('entry["reason"] == "over-deadline"' not in broker or
        not any('"not-run"' in line and '"over-deadline"' in line for line in broker.splitlines())):
    raise SystemExit("H115a: an expired step must be not-run and prevent a pass")
