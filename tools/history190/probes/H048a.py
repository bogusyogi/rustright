from pathlib import Path

source = Path('qualification-gate/src/folder.go').read_text(encoding='utf-8')
if not ('"pid_start"' in source and 'leaderStart(' in source):
    raise SystemExit('H048a: Cleanup cannot distinguish a recycled PID')
