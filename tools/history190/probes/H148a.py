from pathlib import Path

text = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if 'func (r *stageRun) keepEarlier(' not in text or 'r.keepEarlier(build, test)' not in text:
    print('H148a: later same-commit build can overwrite earlier workspace records')
    raise SystemExit(1)
