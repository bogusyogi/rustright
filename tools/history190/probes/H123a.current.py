from pathlib import Path

# d1a6108f retired the write block. Edits invalidate a pass instead.
src = Path("qualification-gate/src")
journey = (src / "e2e/journey_queue_test.go").read_text(encoding="utf-8")
if any((src / name).exists() for name in ("guard.go", "writes.go")) or "an edit does not stop a build: it ends and names the files and stores no pass" not in journey:
    raise SystemExit("H123a: retired write hook returned or edit invalidation lost")
