from pathlib import Path

# 64ab91c7 retired joint compilation to prevent Cargo feature unification.
src = Path("qualification-gate/src")
journey = (src / "e2e/journey_crates_test.go").read_text(encoding="utf-8")
if "compileTogether(" in (src / "stages.go").read_text(encoding="utf-8") or "own_uses/Cargo.toml" not in journey or "own_asks/Cargo.toml" not in journey:
    raise SystemExit("H031b: joint compilation returned or feature-isolation fixture disappeared")
