from pathlib import Path

source = Path('qualification-gate/src/run.go').read_text(encoding='utf-8')
if not ('still running after %.0f s: %s' in source):
    raise SystemExit('H147b: Long-running child steps gave no progress or log location')
