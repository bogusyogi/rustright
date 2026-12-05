#!/bin/zsh
# Read-back of declared exclusive classes on the installed Mac broker: two non-compiling jobs naming the
# same class are submitted together; the receipts must both carry the class, and the second must have
# waited behind the first with blocker exclusive:<class>. Uses a throwaway class, so real runs holding
# mac-heavy-model are not disturbed. Run from a private workspace.
# The account's home from the user database, never from the environment (mac-local-stage.sh says why).
HOME=$(python3 -c 'import os,pwd;print(pwd.getpwuid(os.getuid()).pw_dir)') && export HOME || { echo "cannot read the account's home directory from the user database" >&2; exit 2; }
C="$HOME/Library/Application Support/RustRight/build-control"   # the control root; RightKit/build-control on a host that has not run the managed-roots migration
[ -d "$C" ] || C="$HOME/Library/Application Support/RightKit/build-control"
RT="$HOME/Library/Application Support/RustRight"   # the runtime root: final path, apart from the control root
R="$RT/runtime/rustright"
CLASS="verify-$$"
cd /Volumes/D/claude/cutright || exit 2
OUT1=$(mktemp); OUT2=$(mktemp)
RUSTRIGHT_EXCLUSIVE="$CLASS" "$R" cargo metadata --no-deps --format-version 1 > /dev/null 2> "$OUT1" &
P1=$!
RUSTRIGHT_EXCLUSIVE="$CLASS" "$R" cargo metadata --no-deps --format-version 1 > /dev/null 2> "$OUT2" &
P2=$!
wait $P1; E1=$?; wait $P2; E2=$?
ID1=$(grep -o 'request [0-9a-f-]*' "$OUT1" | head -1 | cut -d' ' -f2)
ID2=$(grep -o 'request [0-9a-f-]*' "$OUT2" | head -1 | cut -d' ' -f2)
echo "exit codes: $E1 $E2"
for ID in "$ID1" "$ID2"; do
  "$R" status "$ID" | python3 -c "
import sys,json
d=json.loads(sys.stdin.read().strip().splitlines()[-1])
r=d.get('receipt') or {}
print(d.get('id','')[:8], d.get('state'), 'exclusive=',d.get('exclusive'), 'blockers=',[b.get('reason') for b in (r.get('scheduler') or {}).get('blockers',[])], 'queueMs=',d.get('queueMs'), 'survivors=',len(r.get('survivors',[])))"
done
grep -h "\"$ID1\"\|\"$ID2\"" "$C/logs/events.ndjson" | grep -E '"SCHEDULER_PERMIT"' | cut -c1-420
rm -f "$OUT1" "$OUT2"
