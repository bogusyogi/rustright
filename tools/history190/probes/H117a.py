from pathlib import Path

root = Path("qualification-gate/src/internal/discover")
if ("func (f *finder) lintChecks(" not in (root / "cargo.go").read_text(encoding="utf-8")
        or "f.lintChecks()" not in (root / "discover.go").read_text(encoding="utf-8")):
    raise SystemExit("H117a: discovery did not include automatic lint checks")
