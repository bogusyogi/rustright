from pathlib import Path

source = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
if not (', false, r.rkey, logDir, started+stepTimeoutS)' in source and 'r.lint(deadline, say)' in source and ', true, r.rkey, p("logs", "checks"' in source):
    raise SystemExit('H301: Lint or type work entered preflight instead of the build')
