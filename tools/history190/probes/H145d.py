from pathlib import Path

source = Path('qualification-gate/src/classa.go').read_text(encoding='utf-8')
if not ('func changedAt(name string)' in source and 'os.Lstat(name)' in source and 'up := filepath.Dir(name)' in source):
    raise SystemExit('H145d: Deleted inputs could not be dated against completed checks')
