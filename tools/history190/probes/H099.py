from pathlib import Path
p=Path('qualification-gate/src/lints.go')
if not p.exists():
    raise SystemExit('H099: joint lint implementation missing')
s=p.read_text(encoding='utf-8')
if 'type jointLint' not in s:
    raise SystemExit('H099: joint lint implementation missing')
