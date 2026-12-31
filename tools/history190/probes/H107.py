from pathlib import Path
s=Path('qualification-gate/src/internal/discover/cargo.go').read_text(encoding='utf-8')
if 'strict-dep-builds=false' not in s:
    raise SystemExit('H107: undecided dependency install still blocks lint')
