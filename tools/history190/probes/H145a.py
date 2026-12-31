from pathlib import Path

source = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
if not ('usesCargo(repo, sha, steps)' in source and 'namesCargo.MatchString(s.Cmd)' in source):
    raise SystemExit('H145a: Non-compiling jobs stood in the Cargo line')
