from pathlib import Path

def main():
    s = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
    if 'func tellPulse(flag string)' not in s or '"chat", "send", "watchdog"' not in s:
        raise SystemExit('H076b: Gate flags do not reach the watchdog helper')

if __name__ == '__main__': main()
