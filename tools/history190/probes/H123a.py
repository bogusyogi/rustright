from pathlib import Path
def main():
    if not Path('qualification-gate/src/writes.go').exists(): raise SystemExit('H123a: writes.go missing')
    text = Path('qualification-gate/src/writes.go').read_text(encoding='utf-8')
    if 'cmdHook answers an agent' not in text: raise SystemExit('H123a: hook identity missing')
    print('H123a: write block identity is retained')
if __name__ == '__main__': main()
