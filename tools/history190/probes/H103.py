from pathlib import Path
s=Path('qualification-gate/src/e2e/journey_refusals_test.go').read_text(encoding='utf-8')
if 't.Skip("CI and a container build it")' in s:
    raise SystemExit('H103: CI-only journey still skips on Linux/CI')
if 'j.noted() != "built"' not in s:
    raise SystemExit('H103: CI-only journey does not assert hosted build')
