from pathlib import Path
s=Path('qualification-gate/src/proc_windows.go').read_text(encoding='utf-8')
d=Path('qualification-gate/src/detach.go').read_text(encoding='utf-8')
if 'terminateJob' not in s or 'func stopRun' not in s or 'onStopRequest' not in d:
    raise SystemExit('H104: Windows stop-request and owned-tree termination sequence missing')
