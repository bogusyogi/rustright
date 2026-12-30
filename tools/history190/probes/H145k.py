from pathlib import Path

source = '\n'.join(p.read_text(encoding='utf-8') for p in Path('qualification-gate/src').glob('*.go') if not p.name.endswith('_test.go'))
if not ('func rewrittenOutputs(' in source and 'len(step.Outputs) == 0' in source and 'return later.Run' in source):
    raise SystemExit('H145k: A later step rewrote a published output without invalidating it')
