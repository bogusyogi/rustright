from pathlib import Path

source = Path('qualification-gate/src/pipeline.go').read_text(encoding='utf-8')
if not ('hit = hit && str(lastBuilt' in source and 'testExesKept(' in source):
    raise SystemExit('H047: A cached compile survives missing test programs')
