from pathlib import Path

files = list(Path('qualification-gate/src/e2e').glob('*.go'))
journeys = Path('qualification-gate/src/e2e/journeys_test.go')
if journeys.is_file():
    ok = '"kind": "node", "reads": []string{"src"}' in journeys.read_text(encoding='utf-8')
else:
    ok = any('"kind": "node"' in file.read_text(encoding='utf-8') for file in files)
if not ok:
    print('H139: non-compiling journey fixture is still admitted as a compile-capable workspace')
    raise SystemExit(1)
