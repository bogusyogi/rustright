from pathlib import Path
import re

src = Path("qualification-gate/src")
version = re.search(r'var version = "([^"]+)"', (src / "cli.go").read_text(encoding="utf-8"))[1]
tests = "\n".join(f.read_text(encoding="utf-8") for f in (src / "e2e").glob("*_test.go"))
if f'strings.HasPrefix(out, "simple-gate {version} ")' not in tests:
    raise SystemExit("H173a: version journey disagrees with CLI version " + version)
