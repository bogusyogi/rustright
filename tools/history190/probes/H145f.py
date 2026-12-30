from pathlib import Path

source = Path('qualification-gate/src/internal/discover/cargo.go').read_text(encoding='utf-8')
if not ('func (f *finder) releaseChecks' in source and 'rightKitFrom(f.read, at,' in source):
    raise SystemExit('H145f: App release requirements were absent from discovery')
