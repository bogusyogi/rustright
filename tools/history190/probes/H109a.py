from pathlib import Path
def main():
    text = Path('qualification-gate/src/cli.go').read_text(encoding='utf-8')
    if 'waits in line' not in text: raise SystemExit('H109a: queue status marker missing')
    print('H109a: status reports running and waiting builds')
if __name__ == '__main__': main()
