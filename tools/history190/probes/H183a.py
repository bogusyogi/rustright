from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if 'env["CARGO_HOME"] = realPath(filepath.Dir(cargoConfig()))' not in text:
    print("H183a: Cargo home is not canonicalized for every step")
    raise SystemExit(1)
