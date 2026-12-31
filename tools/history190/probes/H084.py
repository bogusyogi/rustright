from pathlib import Path

def main():
    s = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
    if 'asked := strings.Fields(str(job, "named"))' not in s:
        raise SystemExit('H084: multi-workspace named pass is reduced to one workspace')

if __name__ == '__main__': main()
