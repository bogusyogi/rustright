from pathlib import Path

def main():
    text = Path('qualification-gate/src/members.go').read_text(encoding='utf-8')
    if 'fixedAnswers.Load(key)' not in text or 'fixedAnswers.Store(key, found)' not in text:
        raise SystemExit('H003: Cargo manifests are reread before every compiling step')

if __name__ == '__main__':
    main()
