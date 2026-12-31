from pathlib import Path

config = Path('qualification-gate/src/config.go').read_text(encoding='utf-8')
util = Path('qualification-gate/src/util.go').read_text(encoding='utf-8')
if 'return realPath(filepath.Join(append([]string{resolved}, suffix...)...)), nil' not in config or 'func realPath(' not in util:
    print('H144: junction-resolved Cargo/rustup paths are not canonicalized')
    raise SystemExit(1)
