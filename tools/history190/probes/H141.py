from pathlib import Path

commit = Path('qualification-gate/src/commit.go').read_text(encoding='utf-8')
broker = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
folder = Path('qualification-gate/src/folder.go').read_text(encoding='utf-8')
steps = Path('qualification-gate/src/steps.go').read_text(encoding='utf-8')
need = ('func folderDiffers', 'go func()', 'listed := make(chan struct{})')
all_text = '\n'.join((commit, broker, folder, steps))
missing = [item for item in need if item not in all_text]
if '50*time.Millisecond' not in all_text and '50 * time.Millisecond' not in all_text:
    missing.append('50*time.Millisecond')
if missing:
    print('H141: discovery/test scheduling does not batch independent work: ' + ', '.join(missing))
    raise SystemExit(1)
