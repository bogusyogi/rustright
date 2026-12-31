from pathlib import Path

text = Path('qualification-gate/src/commit.go').read_text(encoding='utf-8')
need = ('os.Stat(theirs)', 'os.Chtimes(index, made.ModTime(), made.ModTime())',
        'GIT_INDEX_FILE')
missing = [item for item in need if item not in text]
if missing:
    print('H133: staged-index mtime preservation missing: ' + ', '.join(missing))
    raise SystemExit(1)
