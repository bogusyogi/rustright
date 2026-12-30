from pathlib import Path

source = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
if not ('refusedWrite.MatchString(' in source and 'Operation not permitted|Permission denied|Access is denied' in source):
    raise SystemExit('H145b: Compiler denied a file was blamed on source')
