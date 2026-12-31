from pathlib import Path

def main():
    s = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
    if 'str(before, "status") == "pass"' not in s:
        raise SystemExit('H090b: failed preflight names leak into later requests')

if __name__ == '__main__': main()
