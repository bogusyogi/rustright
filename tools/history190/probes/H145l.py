from pathlib import Path

source = '\n'.join(p.read_text(encoding='utf-8') for p in Path('qualification-gate/src').glob('*.go') if not p.name.endswith('_test.go'))
if not ('for _, run := range cargoRuns(cmd)' in source and 'release, folder := false, false' in source):
    raise SystemExit('H145l: Compound commands evaded Cargo build-mode validation')
