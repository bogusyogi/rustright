from pathlib import Path

source = Path('qualification-gate/src/config.go').read_text(encoding='utf-8')
if not ('value := didNotRun' in source and 'if version == didNotRun' in source):
    raise SystemExit('H027: A cached Go binary or preflight gives no answer and is blamed for a version mismatch')
