from pathlib import Path

text = Path('qualification-gate/src/run.go').read_text(encoding='utf-8')
if 'func toolMissing(' not in text or 'code == 127' not in text or 'code == 9009' not in text:
    print('H147a: missing executable is not classified as a host tool fault')
    raise SystemExit(1)
