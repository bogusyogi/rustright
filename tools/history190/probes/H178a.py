from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if "tool+exeSuffix" not in text:
    print("H178a: Windows cargo/rustc test executable lookup lacks suffix")
    raise SystemExit(1)
