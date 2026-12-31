from pathlib import Path

shared = Path('qualification-gate/src/shared.go').read_text(encoding='utf-8')
harness = Path('qualification-gate/src/e2e/harness_test.go').read_text(encoding='utf-8')
need = ('var sharedRoot = fixedRoot', 'func fixedRoot(', 'one build folder for this machine',
        'gateIn(b.tmp, "doctor")')
all_text = shared + '\n' + harness
missing = [item for item in need if item not in all_text]
if missing:
    print('H149: Gate own tests do not use the machine folder and shared lane: ' + ', '.join(missing))
    raise SystemExit(1)
