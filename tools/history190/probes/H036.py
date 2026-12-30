from pathlib import Path

source = Path('qualification-gate/src/e2e/testdata/teststep/main.go').read_text(encoding='utf-8')
if not ('runtime.GOOS == "windows" && os.IsPermission(err)' in source):
    raise SystemExit('H036: A pending deletion on Windows fails the hold fixture')
