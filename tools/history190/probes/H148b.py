from pathlib import Path

text = Path('qualification-gate/src/internal/discover/discover.go').read_text(encoding='utf-8')
if 'go test -count=1 -timeout=55m ./' not in text:
    print('H148b: discovered Go tests do not have the 55-minute timeout')
    raise SystemExit(1)
