from pathlib import Path
s=Path('qualification-gate/src/e2e/journey_crates_test.go').read_text(encoding='utf-8')
if 'b:3 not-run' in s or 'b:2 not-run' not in s:
    raise SystemExit('H102: Class B cardinality journey still reports the removed third step')
