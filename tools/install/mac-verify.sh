#!/bin/zsh
# Read-back of the installed Mac broker: process, version, list, one non-compiling job in a private workspace.
# The account's home from the user database, never from the environment (mac-local-stage.sh says why).
HOME=$(python3 -c 'import os,pwd;print(pwd.getpwuid(os.getuid()).pw_dir)') && export HOME || { echo "cannot read the account's home directory from the user database" >&2; exit 2; }
C="$HOME/Library/Application Support/RustRight/build-control"   # the control root; RightKit/build-control on a host that has not run the managed-roots migration
[ -d "$C" ] || C="$HOME/Library/Application Support/RightKit/build-control"
RT="$HOME/Library/Application Support/RustRight"   # the runtime root: final path, apart from the control root
# The host has two broker entries that alternate between cutovers (interface item 22); the live runtime's manifest names the one it runs under.
ENTRY=$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('liveEntry') or 'dev.rustright.broker')" "$RT/runtime/runtime-manifest.json" 2>/dev/null || echo dev.rustright.broker)
echo "live entry $ENTRY"
launchctl print "gui/$(id -u)/$ENTRY" 2>/dev/null | grep -E "state =|program =|pid =" | head -4
PID=$(launchctl print "gui/$(id -u)/$ENTRY" 2>/dev/null | awk '/pid =/{print $3; exit}')
ps -p "$PID" -o pid,etime,command | cut -c1-230
python3 -c "import json,sys;print('version',json.load(open(sys.argv[1]))['version'])" "$RT/runtime/runtime-manifest.json"
"$RT/runtime/rustright" list | python3 -c "
import sys,json
d=json.load(sys.stdin); print({k:(v if not isinstance(v,list) else len(v)) for k,v in d.items() if k in ('type','inFlight','unavailable','broker')})"
cd /Volumes/D/claude/cutright && "$RT/runtime/rustright" cargo --version 2>&1 | tail -2
echo "job exit=$?"
grep -hE "BROKER_READY|NOFILE|RECOVERY_COMPLETE|GENERATION_GC|TEMP_SWEEP|DATA_ROOT|UNREADABLE|EPERM" "$C"/logs/*.ndjson 2>/dev/null | tail -8 | cut -c1-300
