from pathlib import Path

source = Path('qualification-gate/src/dispatch.go').read_text(encoding='utf-8')
if not ('func ciPolicy(' in source and 'workflow_dispatch' in source and 'CI starts only when asked' in source):
    raise SystemExit('H145e: Automatic workflow starts were accepted by CI validation')
