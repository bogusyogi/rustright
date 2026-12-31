from pathlib import Path

source = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if not ('func tellFlags(' in source and 'func flagsOf(' in source and 'tellAdrian(' in source):
    raise SystemExit('H145g: Long runs reached limits without a live notification')
