from pathlib import Path

source = Path('qualification-gate/src/lock.go').read_text(encoding='utf-8')
if not ('l.last &&' in source and 'testsWaitAtMost' in source and 'l.last = false' in source):
    raise SystemExit('H046a: A test compile can yield the lane indefinitely')
