from pathlib import Path

source = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if not ('lockBuilds(selected' in source and 'ws.Kind == "go"' in source and 'lockRepo(' in source):
    raise SystemExit('H046b: Concurrent builds of one Go workspace can collide')
