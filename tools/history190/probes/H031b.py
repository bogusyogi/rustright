from pathlib import Path

path = Path('qualification-gate/src/broker.go')
source = path.read_text(encoding='utf-8') if path.is_file() else ''
if not ('job["changed"] = l.edited' in source and 'mixed := job["changed"] != nil' in source):
    raise SystemExit('H031b: Edits during a grouped build did not invalidate dependent output')
