from pathlib import Path

def main():
    s = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
    need = ('linted = append(linted, ws.ID)',
            'lint errors in " + strings.Join(linted, ", ")',
            'nothing was compiled')
    if not all(x in s for x in need):
        raise SystemExit('H072: lint failures are not aggregated by workspace and compilation stop')

if __name__ == '__main__': main()
