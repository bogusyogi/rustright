from pathlib import Path

path = Path("qualification-gate/src/config.go")
text = path.read_text(encoding="utf-8") if path.exists() else ""
if "cargoHome := realPath(filepath.Dir(cargoConfig()))" not in text or "for d := realPath(home())" not in text:
    print("H189a: machine Cargo key still distinguishes symlink spellings")
    raise SystemExit(1)
