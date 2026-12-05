#!/bin/zsh
# Installs a staged build on the Mac at the first instant the installer's drain check is clear.
# Run detached (nohup). It never stops a broker with work in flight: the cutover script uses a 15 s
# drain timeout, so a job arriving between the check and the install makes it back off and retry.
# Usage: mac-armed.sh <short sha> <scratch dir>     Status file: <scratch>/mac-armed-<sha>.status
SH="$1"; S="$2"
# The account's home from the user database, never from the environment (mac-local-stage.sh says why).
HOME=$(python3 -c 'import os,pwd;print(pwd.getpwuid(os.getuid()).pw_dir)') && export HOME || { echo "cannot read the account's home directory from the user database" >&2; exit 2; }
C="$HOME/Library/Application Support/RustRight/build-control"   # the control root; RightKit/build-control on a host that has not run the managed-roots migration
[ -d "$C" ] || C="$HOME/Library/Application Support/RightKit/build-control"
RT="$HOME/Library/Application Support/RustRight"   # the runtime root: final path, apart from the control root
STATUS="$S/mac-armed-$SH.status"
rm -f "$STATUS"
for i in $(seq 1 480); do
  if "$S/mac-cutover-$SH.sh" 2>&1 | grep -q "^drain: clear"; then
    "$S/mac-cutover-$SH.sh" --apply > "$S/mac-cutover-$SH.log" 2>&1
    rc=$?
    echo "attempt $i exit=$rc at $(date +%T)" >> "$STATUS"
    if [ $rc -eq 0 ]; then grep -o "\"version\":\"[^\"]*\"" "$RT/runtime/runtime-manifest.json" >> "$STATUS"; echo DONE >> "$STATUS"; exit 0; fi
    # Exit 7: the cutover committed and only the gate's broker pin was not rotated. The install is done; a second cutover would be wrong. Stop and say so.
    if [ $rc -eq 7 ]; then grep -o "\"version\":\"[^\"]*\"" "$RT/runtime/runtime-manifest.json" >> "$STATUS"; echo "INSTALLED_PIN_NOT_ROTATED (see $S/mac-cutover-$SH.log for the one command to run)" >> "$STATUS"; exit 7; fi
  fi
  sleep 30
done
echo GAVE_UP >> "$STATUS"
