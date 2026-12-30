from pathlib import Path

commit = Path('qualification-gate/src/commit.go').read_text(encoding='utf-8')
unix = Path('qualification-gate/src/proc_unix.go').read_text(encoding='utf-8')
windows = Path('qualification-gate/src/proc_windows.go').read_text(encoding='utf-8')
need = ('gitProgram', 'exec.Command(gitProgram()', 'noConsole(c)',
        'CREATE_NO_WINDOW', 'func noConsole')
all_text = '\n'.join((commit, unix, windows))
missing = [item for item in need if item not in all_text]
if missing:
    print('H140: owned Git process lacks reuse/window suppression: ' + ', '.join(missing))
    raise SystemExit(1)
