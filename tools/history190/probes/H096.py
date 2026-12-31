from pathlib import Path
s=Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
if 'CARGO_BUILD_TARGET' not in s or 'func hostTriple' not in s:
    raise SystemExit('H096: Cargo steps lack host target propagation')
