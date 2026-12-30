from pathlib import Path

def main():
    text = Path('qualification-gate/src/cli.go').read_text(encoding='utf-8')
    if 'lintsAlone()' not in text or 'classAPassed(repo, sha, cfg, named, true)' not in text:
        raise SystemExit('H006: a lint-only repository can be reported stored without rerunning lints')

if __name__ == '__main__':
    main()
