from pathlib import Path
s=Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
if 'func execute' not in s or 'pause()' not in s:
    raise SystemExit('H105: compile lane release boundary missing')
