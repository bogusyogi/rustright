#!/bin/zsh
# Read-back of the full-output log on the installed Mac broker: a job that prints far more than the
# receipt's head and tail windows must leave a file, named by the receipt, holding every byte.
# The account's home from the user database, never from the environment (mac-local-stage.sh says why).
HOME=$(python3 -c 'import os,pwd;print(pwd.getpwuid(os.getuid()).pw_dir)') && export HOME || { echo "cannot read the account's home directory from the user database" >&2; exit 2; }
C="$HOME/Library/Application Support/RustRight/build-control"   # the control root; RightKit/build-control on a host that has not run the managed-roots migration
[ -d "$C" ] || C="$HOME/Library/Application Support/RightKit/build-control"
RT="$HOME/Library/Application Support/RustRight"   # the runtime root: final path, apart from the control root
R="$RT/runtime/rustright"
cd /Volumes/D/claude/cutright || exit 2
OUT=$(mktemp)
"$R" cargo metadata --format-version 1 > "$OUT.stdout" 2> "$OUT"
echo "job exit=$?  client received $(wc -c < "$OUT.stdout" | tr -d ' ') bytes of stdout"
ID=$(grep -o 'request [0-9a-f-]*' "$OUT" | head -1 | cut -d' ' -f2)
"$R" status "$ID" | python3 -c "
import sys,json,os
d=json.loads(sys.stdin.read().strip().splitlines()[-1]); o=(d.get('receipt') or {}).get('output') or {}
log=o.get('log') or {}
print('receipt: bytes',o.get('bytes'),'head',len(o.get('head','')),'tail',len(o.get('tail','')),'log',log)
p=log.get('path')
if p: print('file exists',os.path.exists(p),'size',os.path.getsize(p) if os.path.exists(p) else None,'matches receipt bytes',os.path.exists(p) and os.path.getsize(p)==o.get('bytes'))"
rm -f "$OUT" "$OUT.stdout"
