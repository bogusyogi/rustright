from pathlib import Path

source = Path('qualification-gate/src/standard.go').read_text(encoding='utf-8')
if not ('func stdPlain(' in source and 'strings.ReplaceAll(text, "\\r\\n", "\\n")' in source):
    raise SystemExit('H145h: Formatting differences confused TOML policy checks')
