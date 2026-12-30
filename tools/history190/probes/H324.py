from pathlib import Path

source = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if not ('tests: not run' in source):
    raise SystemExit('H324: Unrun end-to-end tests appeared successful')
