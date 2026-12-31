from pathlib import Path

source = Path('qualification-gate/src/internal/discover/cargo.go').read_text(encoding='utf-8')
if not ('f.cfg.docTests && hasLib && !tested' in source):
    raise SystemExit('H014: A library with ordinary tests schedules a second doctest step')
