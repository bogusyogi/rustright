Set-Location D:\Claude\cutright
# The host has two broker entries that alternate between cutovers (interface item 22); the live runtime's manifest names the one it runs under.
$liveEntry = 'RustRightBroker'
$liveManifest = 'D:\.rustright\runtime\runtime-manifest.json'
if (Test-Path -LiteralPath $liveManifest) {
    # An older manifest has no liveEntry: Set-StrictMode would refuse the bare property read.
    $named = (Get-Content -Raw -LiteralPath $liveManifest | ConvertFrom-Json).PSObject.Properties['liveEntry']
    if ($named -and $named.Value) { $liveEntry = $named.Value }
}
"live entry $liveEntry"
Get-ScheduledTask -TaskName $liveEntry -ErrorAction SilentlyContinue | Select-Object TaskName, State | Format-List | Out-String | ForEach-Object { $_.Trim() }
$sw = [Diagnostics.Stopwatch]::StartNew()
& D:\.rustright\runtime\rustright.exe cargo --version 2>&1 | Select-Object -Last 2
"job exit=$LASTEXITCODE in $([int]$sw.Elapsed.TotalSeconds)s"
# The broker's data root is D:\.rustright since the managed-roots migration; a host that has not run it still keeps the broker's log under D:\.rightkit-managed.
$dataRoot = if (Test-Path -LiteralPath D:\.rustright\build-control) { 'D:\.rustright' } else { 'D:\.rightkit-managed' }
$log = Get-ChildItem $dataRoot -Recurse -Filter events.ndjson -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending | Select-Object -First 1
"log=$($log.FullName)"
Get-Content $log.FullName -Tail 300 | Select-String 'BROKER_READY|RECOVERY_COMPLETE|GENERATION_GC|TEMP_SWEEP|CAP_UNENFORCEABLE' | Select-Object -Last 5 | ForEach-Object { $_.Line.Substring(0, [Math]::Min(420, $_.Line.Length)) }
