from pathlib import Path

folder = Path('qualification-gate/src/folder.go').read_text(encoding='utf-8')
detach = Path('qualification-gate/src/detach.go').read_text(encoding='utf-8')
stages = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if 'func runOf(' not in folder or 'runOf(' not in detach or 'notStoredBeside' not in stages:
    print('H147d: detached/build lookup does not resolve the owning run/job')
    raise SystemExit(1)
