from pathlib import Path

source = Path('qualification-gate/src/classa.go').read_text(encoding='utf-8')
if not ('func (c *Check) needsNoSetup' in source and 'c.Standard || strings.HasPrefix(c.ID, "fmt-") || strings.HasPrefix(c.ID, "lock-")' in source):
    raise SystemExit('H145c: Standard, formatting and lock checks ran unrelated setup')
