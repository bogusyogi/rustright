from pathlib import Path

source = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
if not ('env.with("GATE_ARRIVED", strconv.FormatInt(arrived.UnixNano(), 10)' in source):
    raise SystemExit('H317: Nested test builds lost their parent queue position')
