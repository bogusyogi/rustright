from pathlib import Path

path = Path('qualification-gate/src/together.go')
source = path.read_text(encoding='utf-8') if path.is_file() else ''
if not ('!slices.Equal(lint[2:4], m[2:4])' in source and '!slices.Equal(lint[2:4], build[2:4])' in source):
    raise SystemExit('H031: Joint compilation mixed incompatible lint and build selections')
