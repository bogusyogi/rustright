from pathlib import Path

text = Path('qualification-gate/src/e2e/journey_queue_test.go').read_text(encoding='utf-8')
if 'cmd.Stdin = in' not in text and 'Stdin: in' not in text:
    print('H136: journey command does not close inherited stdin with an explicit pipe')
    raise SystemExit(1)
