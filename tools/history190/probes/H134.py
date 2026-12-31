from pathlib import Path

text = Path('qualification-gate/src/standard.go').read_text(encoding='utf-8')
if not ('filesAsked(repo, "")' in text or 'filesAsked(repo, "", 0)' in text) or not ('standardCommit(repo, files)' in text or 'standardAt(repo' in text):
    print('H134: standard does not read the on-disk file tree')
    raise SystemExit(1)
