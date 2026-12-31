from pathlib import Path

def main():
    text = Path('qualification-gate/src/cli.go').read_text(encoding='utf-8')
    old = 'str(build, "tree") == tree' in text and 's["status"] == "fail"' in text
    current = 'space["status"] == "fail"' in text and 'str(space, "reason")' in text
    if not (old or current):
        raise SystemExit('H002: failed lint or type check can still be reported as stored')

if __name__ == '__main__':
    main()
