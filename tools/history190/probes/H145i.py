from pathlib import Path

source = '\n'.join(p.read_text(encoding='utf-8') for p in Path('qualification-gate/src').glob('*.go') if not p.name.endswith('_test.go'))
if not ('func minimumMacOS(' in source and 'tauri.conf.json' in source and 'isFixturePath(rel)' in source):
    raise SystemExit('H145i: Clippy and tests rebuilt macOS crates with inconsistent deployment targets')
