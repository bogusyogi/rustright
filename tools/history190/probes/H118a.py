from pathlib import Path

src = Path("qualification-gate/src/e2e/journey_queue_test.go").read_text(encoding="utf-8")
if 'delete(plan["workspaces"].([]map[string]any)[0], "timeout_s")' not in src or 'noLimit(cfg(' not in src:
    raise SystemExit("H118a: journey still applies a short deadline to a deliberately held build")
