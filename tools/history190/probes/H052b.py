from pathlib import Path

text = Path("qualification-gate/src/internal/discover/discover_test.go").read_text(encoding='utf-8')
if '[workspace.dependencies]' not in text or 'util = { workspace = true }' not in text or 'wantIn(t, "reads"' not in text:
    print("H052b: inherited workspace dependency regression test is missing")
    raise SystemExit(1)
