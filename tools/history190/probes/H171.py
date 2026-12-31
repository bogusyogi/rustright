from pathlib import Path

source = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if not ('run.preflightInTurn(true)' in source and ('r.lockRepo("check.lock"' in source or '"preflight.lock"' in source)):
    raise SystemExit('H171: Preflight waited behind builds of the same project')
