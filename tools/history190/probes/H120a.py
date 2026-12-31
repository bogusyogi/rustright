from pathlib import Path
def main():
    text = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
    if 'job["may_move"] == true && !held.compiled' not in text: raise SystemExit('H120a: edited-build move guard missing')
    print('H120a: edit yields changed result without pass')
if __name__ == '__main__': main()
