from pathlib import Path

def main():
    s = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8') + Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
    lane_wait = 'othersWait()' in s or 'compileQueueWaits(' in s
    if not lane_wait or 'stopped after ' not in s or 'went on after ' not in s:
        raise SystemExit('H074: failed part does not distinguish waiting compile lane from free lane')

if __name__ == '__main__': main()
