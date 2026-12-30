from pathlib import Path

def main():
    s = Path('qualification-gate/src/classa.go').read_text(encoding='utf-8')
    if 'check.ofOnePackage()' not in s or 'ws.touches(check.Dir)' not in s:
        raise SystemExit('H086: unrelated package lint/type check is still planned')

if __name__ == '__main__': main()
