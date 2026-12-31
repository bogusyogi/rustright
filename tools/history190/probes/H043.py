from pathlib import Path

source = Path('qualification-gate/src/proc_windows.go').read_text(encoding='utf-8')
if not ('func endGroup' in source and 'CreationFlags |= 0x00004000' not in source):
    raise SystemExit('H043: Windows tests start below normal priority')
