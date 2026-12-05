# SUPERSEDED by xps-stage.ps1 (Adrian, 2026-10-31: "the only way to build is through the gate ... so always gate"). This captured example takes
# exes that were built outside the gate and a hard-coded commit (ff209cb); it is kept only as a record of the Windows stage and cutover arguments.
# xps-stage.ps1 takes the exes from the gate's compile output for HEAD and writes the cutover script with the commit and version derived from it.
param([switch]$Apply, [switch]$Prepare)
throw 'xps-cutover-example.ps1 is superseded: run tools\install\xps-stage.ps1 (binaries only from the gate compile output for HEAD)'
$ErrorActionPreference = 'Stop'
$d = 'D:\Claude\tmp\activate-ff209cb'
$src = 'D:\Claude\tmp\src-ff209cb'
$C = 'D:\.rustright'   # the control root, also the external root (the managed-roots contract, 2026-11-04: D:\.rightkit-managed before the migration)
$R = 'D:\.rustright'   # the runtime root: final path, apart from the control root
$commit = 'ff209cbcca41414c8c2fb1bcfff0989e58261ef2'
$ri = "$d\rustright-install.exe"
$bs = (Get-FileHash -Algorithm SHA256 "$d\rustright-broker.exe").Hash.ToLower()
$cs = (Get-FileHash -Algorithm SHA256 "$d\rustright.exe").Hash.ToLower()
"broker=$bs"; "client=$cs"
if ($Prepare) {
  if (-not (Test-Path $src)) {
    git clone -q "$d\rr-main2.bundle" $src
    git -C $src -c advice.detachedHead=false checkout -q $commit
  }
  "HEAD=" + (git -C $src rev-parse HEAD)
  & $ri stage --platform windows --control-root $C --broker-binary "$d\rustright-broker.exe" --client-binary "$d\rustright.exe" --broker-sha256 $bs --client-sha256 $cs --commit $commit --source-checkout $src --version rustright-ff209cb --apply
  $staged = "$R\runtime.next"
  "staged=$staged"
  & $ri approve --platform windows --control-root $C --staged $staged --commit $commit --approved-by 'Adrian (Rust broker cutover approved for Mac and XPS, 2026-10-09)' --approved-at ((Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ss.000Z')) --apply
}
$args2 = @('cutover','--platform','win32','--control-root',$C,'--config',"$C\config.json",'--external-root',$C,'--source-revision',$commit,'--source-checkout',$src,'--version','rustright-ff209cb','--task-name','RustRightBroker','--endpoint','\\.\pipe\rustright-broker','--health-workspace','D:\Claude\cutright','--broker-binary',"$d\rustright-broker.exe",'--client-binary',"$d\rustright.exe",'--broker-sha256',$bs,'--client-sha256',$cs,'--drain-timeout-ms','600000','--agent-bin','D:\.rustright\agent-bin')
if ($Apply) { $args2 += '--apply' }
& $ri @args2
"EXIT=$LASTEXITCODE"
