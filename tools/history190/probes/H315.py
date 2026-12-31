from pathlib import Path

source = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if not ('status, machine = "cancelled", ""' in source and 'if status != "cancelled"' in source):
    raise SystemExit('H315: Cancellation recorded machine failure and overwrote earlier build')
