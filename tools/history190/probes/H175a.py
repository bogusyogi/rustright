from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if not ("filepath.Join(holder.path+\".queue\"" in text or "discardTicket()" in text):
    print("H175a: dead compile-lane tickets are not discarded")
    raise SystemExit(1)
