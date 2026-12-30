from pathlib import Path

source = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
if not ('quitTests(' in source and 'tests were announced' in source):
    raise SystemExit('H048b: A Rust test exits without reporting results')
