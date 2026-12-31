from pathlib import Path

text = Path('qualification-gate/src/fetch.go').read_text(encoding='utf-8')
need = ('func pnpmLockCopy(', 'pnpm fetch', 'case "node"')
missing = [item for item in need if item not in text]
if missing:
    print('H147c: node fetch does not copy committed pnpm inputs into an offline store: ' + ', '.join(missing))
    raise SystemExit(1)
