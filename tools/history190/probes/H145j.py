from pathlib import Path

source = '\n'.join(p.read_text(encoding='utf-8') for p in Path('qualification-gate/src').glob('*.go') if not p.name.endswith('_test.go'))
if not ('func missingProgram(' in source and 'env["PATHEXT"]' in source):
    raise SystemExit('H145j: Missing program discovered only after work started')
