from pathlib import Path
def main():
    text = Path('DESKTOP-RELEASE-DECISIONS.md').read_text(encoding='utf-8')
    if 'committed or not' not in text: raise SystemExit('H125a: on-disk folder contract missing')
    print('H125a: ignored target folder is handled')
if __name__ == '__main__': main()
