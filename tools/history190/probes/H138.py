from pathlib import Path

commit = Path('qualification-gate/src/commit.go').read_text(encoding='utf-8')
fetch = Path('qualification-gate/src/fetch.go').read_text(encoding='utf-8')
need = ('func diskID(', 'func filesAsked(repo, rev string')
text = commit + '\n' + fetch
missing = []
for item in need:
    if item not in text:
        missing.append(item)
if 'return diskID(repo' not in text:
    missing.append('return diskID(repo, ...)')
if 'filesAsked(repo,' not in text:
    missing.append('filesAsked(repo, ...)')
if missing:
    print('H138: run identity is not derived from disk files: ' + ', '.join(missing))
    raise SystemExit(1)
