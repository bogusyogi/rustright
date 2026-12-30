from pathlib import Path

path = Path('qualification-gate/src/stages.go')
source = path.read_text(encoding='utf-8') if path.is_file() else ''
if not ('compileTogether(' in source and 'compiledWith(' in source):
    raise SystemExit('H032: Crates of the same build each repeated dependency compilation')
