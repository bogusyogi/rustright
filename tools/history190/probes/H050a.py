from pathlib import Path

text = Path("qualification-gate/src/e2e/journey_queue_test.go").read_text(encoding='utf-8')
if "const limit = 15" not in text or '"timeout_s": limit' not in text or "since.Add((limit + 1) * time.Second)" not in text:
    print("H050a: Dell-safe journey limit regression is missing")
    raise SystemExit(1)
