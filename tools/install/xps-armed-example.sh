#!/bin/zsh
S=/private/tmp/claude-501/-Volumes-D-claude-rustright/542103af-5bb5-4332-84e4-ab90f4c28bc9/scratchpad
ST=$S/xps-armed-1f16bee.status; rm -f $ST
for i in $(seq 1 400); do
  if ssh -o ConnectTimeout=15 win "pwsh -NoProfile -File D:\Claude\tmp\xps-cutover-1f16bee.ps1 2>&1 | Out-String -Width 300" 2>/dev/null | grep -q "^drain: clear"; then
    ssh -o ConnectTimeout=15 -o ServerAliveInterval=20 win "pwsh -NoProfile -File D:\Claude\tmp\xps-cutover-1f16bee.ps1 -Apply 2>&1 | Out-String -Width 400" > $S/xps-cutover-1f16bee.log 2>&1
    if grep -q "cutover committed" $S/xps-cutover-1f16bee.log; then echo "attempt $i committed at $(date +%T)" >> $ST; echo DONE >> $ST; exit 0; fi
    echo "attempt $i refused at $(date +%T)" >> $ST
  fi
  sleep 40
done
echo GAVE_UP >> $ST
