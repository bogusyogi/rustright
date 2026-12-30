from pathlib import Path
s=Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if 'func onlyInCI' in s:
    raise SystemExit('H092: local RightKit is still refused by onlyInCI')
