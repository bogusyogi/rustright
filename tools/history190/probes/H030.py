from pathlib import Path

path = Path('qualification-gate/src/together.go')
source = path.read_text(encoding='utf-8') if path.is_file() else ''
if not ('!strings.HasPrefix(lint[4], " --all-targets ")' in source and '!slices.Equal(lint[2:4], build[2:4])' in source):
    raise SystemExit('H030: A partial lint qualified a crate for joint compilation')
