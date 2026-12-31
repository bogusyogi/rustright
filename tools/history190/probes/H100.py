from pathlib import Path
s=Path('qualification-gate/src/internal/discover/cargo.go').read_text(encoding='utf-8')
if 'for i, ws := range f.apps[at]' not in s or 'tests: not run' not in Path('qualification-gate/src/stages.go').read_text(encoding='utf-8'):
    raise SystemExit('H100: release check scope or no-test status missing')
