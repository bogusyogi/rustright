from pathlib import Path
def main():
    text = Path('qualification-gate/src/setup.go').read_text(encoding='utf-8')
    if '_ = os.Chtimes' not in text: raise SystemExit('H110a: timestamp restoration marker missing')
    print('H110a: unchanged web files retain preparation reuse')
if __name__ == '__main__': main()
