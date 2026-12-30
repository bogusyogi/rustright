from pathlib import Path

def main():
    a = Path('qualification-gate/src/classa.go').read_text(encoding='utf-8')
    s = Path('qualification-gate/src/classa.go').read_text(encoding='utf-8')
    run = Path('qualification-gate/src/run.go').read_text(encoding='utf-8')
    if 'named-workspaces' not in a or 'env = env.with("GATE_WORKSPACES", item.names)' not in s or 'GATE_WORKSPACES' not in run:
        raise SystemExit('H090a: named check lacks selected workspace context')

if __name__ == '__main__': main()
