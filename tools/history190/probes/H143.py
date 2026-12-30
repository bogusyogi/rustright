from pathlib import Path

text = '\n'.join(p.read_text(encoding='utf-8') for p in Path('qualification-gate/src/e2e').glob('*.go'))
need = ('both := []string{"build", "--workspace", "ws", "--workspace", "more"}',
        '"A-more", "A-build"')
missing = [item for item in need if item not in text]
if missing:
    print('H143: lane witness does not request and keep all build parts together: ' + ', '.join(missing))
    raise SystemExit(1)
