from pathlib import Path

text = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
if 'runs, log %s' not in text or 'eprint(fmt.Sprintf' not in text:
    print('H148c: step start does not expose its log path')
    raise SystemExit(1)
