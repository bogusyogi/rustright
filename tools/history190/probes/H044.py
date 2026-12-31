from pathlib import Path

source = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if not ('notBuiltHere(run.repo)' in source and 'refused(a, err)' in source):
    raise SystemExit('H044: A second clone can start a build or CI')
