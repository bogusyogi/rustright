from pathlib import Path

source = Path('qualification-gate/src/e2e/harness_test.go').read_text(encoding='utf-8')
if not ('filepath.Join(quiet, "osascript")' in source and 'GATE_TEST_LEDGER.notices' in source):
    raise SystemExit('H308: Test alerts escaped to the desktop')
