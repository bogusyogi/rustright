#!/bin/zsh
S=/private/tmp/claude-501/-Volumes-D-claude-rustright/542103af-5bb5-4332-84e4-ab90f4c28bc9/scratchpad
C="$HOME/Library/Application Support/RustRight/build-control"   # the control root; RightKit/build-control on a host that has not run the managed-roots migration
[ -d "$C" ] || C="$HOME/Library/Application Support/RightKit/build-control"
RT="$HOME/Library/Application Support/RustRight"   # the runtime root: final path, apart from the control root
N=x
for i in $(seq 1 240); do
  N=$("$RT/runtime/rustright" list 2>/dev/null | python3 -c "import sys,json; print(len(json.load(sys.stdin).get('inFlight',[])))" 2>/dev/null)
  [ "$N" = "0" ] && break
  sleep 30
done
echo "inFlight=$N at $(date +%T)" > $S/mac-armed.status
[ "$N" = "0" ] || { echo "GAVE_UP" >> $S/mac-armed.status; exit 3; }
$S/mac-cutover-29e3499.sh --apply > $S/mac-cutover-29e3499.log 2>&1
echo "exit=$? at $(date +%T)" >> $S/mac-armed.status
grep -o "\"version\":\"[^\"]*\"" "$RT/runtime/runtime-manifest.json" >> $S/mac-armed.status
echo DONE >> $S/mac-armed.status
