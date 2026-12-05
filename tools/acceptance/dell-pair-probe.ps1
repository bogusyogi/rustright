<#
The seven probe cases of reset step 4 (wiring, service, os-process, warm-repeat, cancellation, concurrency, owner-death) against the INSTALLED Dell pair as
it is now: whichever gate the broker pin names and whichever runtime the installer committed. Nothing in this file names a version, a seal or a digest:
each case reads the identities from the host and checks that they agree, so the probe needs no edit after a gate release or a broker cutover (the older
dell-probe.ps1 pins the 0.6.60-era pair and three supervision tools that are gone; bogusyogi/rightkit#1514, step F, 2026-11-25).

Jobs are submitted with the RustRight client from the fixture's managed snapshot, admitted by the fixture's passing whole-repository Class A verdict
(RUSTRIGHT_CLASS_A, RUSTRIGHT_GATE_COMMIT), as the gate's own seam does. Run it after `rightkit-gate check --commit <fixture commit> --full-a` passed for
the fixture, so the snapshot holds that commit and the verdict is fresh. Run it unelevated on the Dell:
  pwsh -NoProfile -NonInteractive -File tools\acceptance\dell-pair-probe.ps1 [-Fixture D:\Claude\rk-witness-fixture] [-Out <dir>]
It writes <Out>\report.json and exits 0 only when all seven cases pass.
#>
param(
    [string]$Fixture = 'D:\Claude\rk-witness-fixture',
    [string]$Managed = 'D:\.rightkit-managed',
    [string]$Runtime = 'D:\.rustright\runtime',
    [string]$Out = ''
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if (-not $Out) { $Out = Join-Path 'D:\scratch\gate-ready' ('pair-probe-' + (Get-Date -AsUTC -Format 'yyyyMMddTHHmmssZ')) }
$null = New-Item -ItemType Directory -Force -Path $Out
$receipts = Join-Path $Managed 'rightkit-build-control\receipts'
$client = Join-Path $Runtime 'rustright.exe'
$report = [ordered]@{ schema = 'rightkit.dell-pair-probe/1'; startedAt = (Get-Date -AsUTC -Format o); cases = [ordered]@{} }

function Note([string]$Case, [bool]$Pass, [string]$Why, $Facts = $null) {
    $report.cases[$Case] = [ordered]@{ verdict = $(if ($Pass) { 'pass' } else { 'fail' }); why = $Why; facts = $Facts }
    Write-Output ("{0,-13} {1}: {2}" -f $Case, $(if ($Pass) { 'pass' } else { 'FAIL' }), $Why)
}
function Read-Git([string]$Root, [string[]]$Words) { $v = & git.exe -C $Root @Words; if ($LASTEXITCODE -ne 0) { throw "git $($Words -join ' ') failed in $Root" }; ($v -join "`n").Trim() }
function Broker-Process { @(Get-CimInstance Win32_Process -Filter "Name='rustright-broker.exe'") }
function Descendants([int]$Root) {
    $all = @(Get-CimInstance Win32_Process | Select-Object ProcessId, ParentProcessId, Name, CreationDate)
    $found = @(); $frontier = @($Root)
    while ($frontier.Count) { $next = @($all | Where-Object { $frontier -contains $_.ParentProcessId }); $found += $next; $frontier = @($next | ForEach-Object ProcessId) }
    return $found
}
function Read-Receipt([string]$Id) { $p = Join-Path $receipts "$Id.json"; if (Test-Path -LiteralPath $p) { Get-Content -LiteralPath $p -Raw | ConvertFrom-Json } else { $null } }

# The fixture's snapshot and its passing verdict: the seam admission every job below uses.
$commit = Read-Git $Fixture @('rev-parse', 'HEAD')
$verdictPath = Join-Path $Managed ("class-a-verdicts\class-a-" + $commit.Substring(0, 12) + '-full-root.json')
if (-not (Test-Path -LiteralPath $verdictPath)) { throw "no whole-repository Class A verdict for the fixture commit $commit ($verdictPath): run rightkit-gate check --commit $commit --full-a in the fixture first" }
$verdict = Get-Content -LiteralPath $verdictPath -Raw | ConvertFrom-Json
if ($verdict.status -ne 'pass' -or $verdict.commit -ne $commit) { throw "the verdict $verdictPath is not a pass for $commit" }
$snapshot = Join-Path $Managed ("snapshots\" + $verdict.repoKey)
$snapCommit = (Get-Content -LiteralPath (Join-Path $snapshot '.rightkit-source-identity.json') -Raw | ConvertFrom-Json -AsHashtable).commit
if ($snapCommit -ne $commit) { throw "the fixture snapshot $snapshot is at $snapCommit, not ${commit}: run the gate check first" }
$report.fixture = [ordered]@{ commit = $commit; snapshot = $snapshot; verdict = $verdictPath }

# The verdict a job in `$Dir` is admitted by: the commit's verdict for exactly that workspace (the broker refuses the root verdict for a nested
# workspace: RK_CLASS_A_INVALID), found among class-a-<commit12>-full-*.json by its "workspace" field.
function Verdict-For([string]$Dir) {
    $rel = [IO.Path]::GetRelativePath($snapshot, $Dir).Replace([char]92, [char]47); if ($rel -eq '') { $rel = '.' }
    foreach ($file in Get-ChildItem -LiteralPath (Split-Path -Parent $verdictPath) -Filter ("class-a-" + $commit.Substring(0, 12) + '-full-*.json')) {
        $v = Get-Content -LiteralPath $file.FullName -Raw | ConvertFrom-Json
        if ($v.workspace -eq $rel -and $v.status -eq 'pass' -and $v.commit -eq $commit) { return $file.FullName }
    }
    throw "no passing Class A verdict of $commit for the workspace $rel"
}
# One client job. Returns { id, exit, code, result, process } once it ends; -Background returns the running process and its output buffer.
function Start-Job-Client([string]$Dir, [string[]]$CargoArgs) {
    $si = [Diagnostics.ProcessStartInfo]::new($client)
    $si.UseShellExecute = $false; $si.CreateNoWindow = $true; $si.RedirectStandardOutput = $true; $si.RedirectStandardError = $true
    $si.WorkingDirectory = $Dir
    foreach ($a in @('cargo') + $CargoArgs) { $si.ArgumentList.Add($a) }
    $si.Environment['RUSTRIGHT_CLASS_A'] = Verdict-For $Dir
    $si.Environment['RUSTRIGHT_GATE_COMMIT'] = $commit
    $p = [Diagnostics.Process]::Start($si)
    $buf = [Text.StringBuilder]::new()
    $handler = { param($s, $e) if ($null -ne $e.Data) { [void]$Event.MessageData.AppendLine($e.Data) } }
    $o = Register-ObjectEvent -InputObject $p -EventName OutputDataReceived -Action $handler -MessageData $buf
    $r = Register-ObjectEvent -InputObject $p -EventName ErrorDataReceived -Action $handler -MessageData $buf
    $p.BeginOutputReadLine(); $p.BeginErrorReadLine()
    return [pscustomobject]@{ Process = $p; Buffer = $buf; Subs = @($o, $r) }
}
function Request-Id($Job, [int]$WaitMs = 120000) {
    $clock = [Diagnostics.Stopwatch]::StartNew()
    while ($clock.ElapsedMilliseconds -lt $WaitMs) {
        $m = [regex]::Match($Job.Buffer.ToString(), 'rustright: request ([0-9a-f-]{36})')
        if ($m.Success) { return $m.Groups[1].Value }
        if ($Job.Process.HasExited) { break }
        Start-Sleep -Milliseconds 200
    }
    return $null
}
function Finish-Job($Job, [int]$WaitMs = 1800000) {
    if (-not $Job.Process.WaitForExit($WaitMs)) { throw 'a probe job did not end in time' }
    $Job.Process.WaitForExit()
    Start-Sleep -Milliseconds 300
    foreach ($s in $Job.Subs) { Unregister-Event -SourceIdentifier $s.Name -ErrorAction SilentlyContinue }
    $text = $Job.Buffer.ToString()
    $m = [regex]::Match($text, '(?m)^rustright-result (\{.*\})\s*$')
    $result = if ($m.Success) { $m.Groups[1].Value | ConvertFrom-Json } else { $null }
    return [pscustomobject]@{ Exit = $Job.Process.ExitCode; Result = $result; Id = $(if ($result) { $result.requestId } else { $null }); Text = $text }
}
function Run-Job([string]$Dir, [string[]]$CargoArgs) { Finish-Job (Start-Job-Client $Dir $CargoArgs) }
function Gone-Within([int]$Root, [int]$Ms) { $c = [Diagnostics.Stopwatch]::StartNew(); while ($c.ElapsedMilliseconds -lt $Ms) { if (-not (Get-Process -Id $Root -ErrorAction SilentlyContinue)) { return $true }; Start-Sleep -Milliseconds 250 }; return $false }

# 1. wiring: the pin, the committed runtime and the live broker name one build.
try {
    $pin = Get-Content -LiteralPath (Join-Path $Managed 'pins\broker-win32.json') -Raw | ConvertFrom-Json
    $manifest = Get-Content -LiteralPath (Join-Path $Runtime 'runtime-manifest.json') -Raw | ConvertFrom-Json
    $readback = Get-Content -LiteralPath (Join-Path $Managed 'install-readback.json') -Raw | ConvertFrom-Json
    $b = Broker-Process
    $digest = $manifest.contentDigest
    # The gate's pin names the broker executable's own sha256; the runtime manifest and the install readback name the runtime's content digest.
    $exe = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $Runtime 'rustright-broker.exe')).Hash.ToLowerInvariant()
    $ok = $b.Count -eq 1 -and $b[0].ExecutablePath -eq (Join-Path $Runtime 'rustright-broker.exe') -and $readback.contentDigest -eq $digest -and $pin.brokerDigest -eq $exe
    Note 'wiring' $ok "runtime $($manifest.version) (content $($digest.Substring(0,12))) is the install readback's; the gate pin names the live broker executable $($exe.Substring(0,12)) (pin $($pin.brokerDigest.Substring(0,12)))" ([ordered]@{ version = $manifest.version; digest = $digest; brokerExe = $exe; pin = $pin.brokerDigest; brokerPid = $(if ($b.Count) { $b[0].ProcessId }) })
} catch { Note 'wiring' $false $_.Exception.Message }

# 2. service: exactly one broker, started by the installed launcher of the scheduled task.
try {
    $b = Broker-Process
    $parent = if ($b.Count -eq 1) { Get-CimInstance Win32_Process -Filter "ProcessId=$($b[0].ParentProcessId)" } else { $null }
    $task = Get-ScheduledTask -ErrorAction SilentlyContinue | Where-Object { @($_.Actions | Where-Object { "$($_.Execute) $($_.Arguments)" -match 'broker-launch\.vbs' }).Count -gt 0 } | Select-Object -First 1
    $ok = $b.Count -eq 1 -and $parent -and $parent.ExecutablePath -eq "$env:SystemRoot\System32\wscript.exe" -and $parent.CommandLine -match 'broker-launch\.vbs' -and $task -and $task.State -ne 'Disabled'
    Note 'service' $ok "one broker (pid $($b[0].ProcessId)) under wscript broker-launch.vbs; task $($task.TaskName) is $($task.State)"
} catch { Note 'service' $false $_.Exception.Message }

# The snapshot lock the broker requires of a seam job (RK_SNAPSHOT_LOCK otherwise): { pid, identity, commit, token } of a live holder, as the gate writes it
# (gate-seam.mjs snapshotLockBody). This process holds it for the job cases and removes it at the end; it refuses to start if anyone else holds it.
$lockFile = "$snapshot.lock"
if (Test-Path -LiteralPath $lockFile) { throw "the snapshot lock $lockFile is held: $(Get-Content -LiteralPath $lockFile -Raw)" }
$me = Get-Process -Id $PID
$identity = "win32:${PID}:$(([DateTimeOffset]$me.StartTime.ToUniversalTime()).ToUnixTimeMilliseconds())"
$lockBody = [ordered]@{ pid = $PID; identity = $identity; commit = $commit; token = [guid]::NewGuid().ToString() } | ConvertTo-Json -Compress
[IO.File]::WriteAllText($lockFile, $lockBody, [Text.UTF8Encoding]::new($false))
$report.lock = [ordered]@{ file = $lockFile; identity = $identity }
function Field($Object, [string]$Name) { if ($null -ne $Object -and $Object.PSObject.Properties[$Name]) { $Object.$Name } else { $null } }

# 3. os-process: a job runs under the broker and leaves nothing behind.
$leaf = Join-Path $snapshot 'rk'
$first = $null
try {
    $first = Run-Job $leaf @('check', '-p', 'rk-leaf', '--locked')
    $rec = if ($first.Id) { Read-Receipt $first.Id } else { $null }
    $brokerPid = (Broker-Process)[0].ProcessId
    $left = @(Descendants $brokerPid | Where-Object { $_.Name -in @('cargo.exe', 'rustc.exe', 'clippy-driver.exe') })
    $ok = $first.Exit -eq 0 -and $rec -and (Field $rec 'status') -eq 'SUCCEEDED' -and @($left).Count -eq 0
    Note 'os-process' $ok "job $($first.Id) exit $($first.Exit), receipt $(Field $rec 'status'); cargo/rustc left under the broker: $(@($left).Count)"
} catch { Note 'os-process' $false $_.Exception.Message }

# 4. warm-repeat: the same request again compiles nothing.
try {
    $second = Run-Job $leaf @('check', '-p', 'rk-leaf', '--locked')
    $rec = if ($second.Id) { Read-Receipt $second.Id } else { $null }
    $compiled = Field (Field (Field $rec 'cache') 'delta') 'compilations'
    $ok = $second.Exit -eq 0 -and $rec -and (Field $rec 'status') -eq 'SUCCEEDED' -and $compiled -eq 0
    Note 'warm-repeat' $ok "job $($second.Id) exit $($second.Exit); compilations in its window: $compiled"
} catch { Note 'warm-repeat' $false $_.Exception.Message }

# The long job for cancellation and owner death must be RUNNING when it is cancelled or its client killed. The broker keeps its outputs, so a build that
# already ran ends in milliseconds; and app/src-tauri's build script needs the staged sidecar a bare snapshot lacks, so it fails within two seconds. Each case
# takes the first candidate still running after 3 s; one that ends sooner (already built, or failing) is passed over and named in the report. Every broker
# build is release (RK_PROFILE_REFUSED otherwise) and carries no cargo --config. First: the fixture's rk-slow crate with its `slow` feature, whose build script
# sleeps 20 s; its result is kept per target once built, so the host build and two cross-target checks each serve one probe run. Then plain release builds.
$rk = Join-Path $snapshot 'rk'
$candidates = @(
    foreach ($t in @($null, 'aarch64-apple-darwin', 'x86_64-unknown-linux-gnu')) {
        $verb = if ($t) { 'check' } else { 'build' }
        [pscustomobject]@{ Dir = $rk; Args = @($verb, '--release', '--locked', '-p', 'rk-slow', '--features', 'slow') + $(if ($t) { @('--target', $t) } else { @() }); Name = "rk $verb -p rk-slow --features slow$(if ($t) { " --target $t" })" }
    }
    foreach ($ws in @('app\engine', 'crates\rightkit-a', 'crates\rightkit-b', 'tools', 'rk')) {
        if (Test-Path -LiteralPath (Join-Path (Join-Path $snapshot $ws) 'Cargo.toml')) { [pscustomobject]@{ Dir = (Join-Path $snapshot $ws); Args = @('build', '--release', '--locked', '--workspace', '--all-targets'); Name = "$ws build --release --all-targets" } }
    }
)
$script:used = @{}
function Start-Running-Job([string]$Case) {
    $skipped = @()
    foreach ($c in $candidates) {
        if ($script:used.ContainsKey($c.Name)) { continue }
        $script:used[$c.Name] = $true
        $job = Start-Job-Client $c.Dir $c.Args
        $id = Request-Id $job
        Start-Sleep -Seconds 3
        if ($id -and -not $job.Process.HasExited) { $report.cases[$Case + ':job'] = [ordered]@{ build = $c.Name; skipped = $skipped }; return [pscustomobject]@{ Job = $job; Id = $id; Name = $c.Name } }
        $end = Finish-Job $job 600000; $skipped += "$($c.Name) (ended, exit $($end.Exit))"
    }
    throw "no candidate build was still running after 3 s: $($skipped -join '; ')"
}

# 5. cancellation: cancel a running job through the client; the broker ends its whole tree.
try {
    $running = Start-Running-Job 'cancellation'; $job = $running.Job; $id = $running.Id
    $si = [Diagnostics.ProcessStartInfo]::new($client); $si.UseShellExecute = $false; $si.CreateNoWindow = $true; $si.RedirectStandardOutput = $true; $si.RedirectStandardError = $true
    foreach ($a in @('cancel', $id)) { $si.ArgumentList.Add($a) }
    $c = [Diagnostics.Process]::Start($si); $c.WaitForExit(120000) | Out-Null
    $end = Finish-Job $job 600000
    Start-Sleep -Seconds 3
    $rec = Read-Receipt $id
    $brokerPid = (Broker-Process)[0].ProcessId
    $left = @(Descendants $brokerPid | Where-Object { $_.Name -in @('cargo.exe', 'rustc.exe') })
    $reap = Field $rec 'reap'; $reapStatus = Field $reap 'status'
    # The receipt must record the cancellation: a job that failed on its own is not a cancelled one.
    $ok = $rec -and $null -ne (Field $rec 'cancellation') -and (Field $rec 'status') -ne 'SUCCEEDED' -and $end.Exit -ne 0 -and @($left).Count -eq 0 -and $reapStatus -ne 'REAP_PENDING'
    Note 'cancellation' $ok "job $id cancelled: client exit $($end.Exit), receipt $(Field $rec 'status'), reap $reapStatus; cargo/rustc left: $(@($left).Count)"
} catch { Note 'cancellation' $false $_.Exception.Message }

# 6. concurrency: two jobs of two workspaces at once; both end correctly.
try {
    $a = Start-Job-Client $leaf @('check', '-p', 'rk-leaf', '--locked', '--all-targets')
    $tools = Join-Path $snapshot 'tools'; if (-not (Test-Path -LiteralPath (Join-Path $tools 'Cargo.toml'))) { $tools = Join-Path $snapshot 'crates\rightkit-a' }
    $bj = Start-Job-Client $tools @('check', '--locked', '--workspace')
    $ra = Finish-Job $a; $rb = Finish-Job $bj
    $ok = $ra.Exit -eq 0 -and $rb.Exit -eq 0
    Note 'concurrency' $ok "two jobs at once: $($ra.Id) exit $($ra.Exit), $($rb.Id) exit $($rb.Exit)"
} catch { Note 'concurrency' $false $_.Exception.Message }

# 7. owner-death: the job's OWNER dies mid-job; the broker ends the tree and admits the next job. The owner the broker watches is the snapshot lock's
# holder (the gate, normally), not the client: a client killed alone leaves the job to finish (seen 2026-11-25: receipt SUCCEEDED). So this case hands the
# lock to a separate holder process, starts the job, and kills the holder.
$holder = $null
try {
    $holder = Start-Process -FilePath (Get-Process -Id $PID).Path -ArgumentList @('-NoProfile', '-NonInteractive', '-Command', 'Start-Sleep -Seconds 900') -PassThru -WindowStyle Hidden
    Start-Sleep -Seconds 1
    $hp = Get-Process -Id $holder.Id
    $holderIdentity = "win32:$($holder.Id):$(([DateTimeOffset]$hp.StartTime.ToUniversalTime()).ToUnixTimeMilliseconds())"
    $holderBody = [ordered]@{ pid = $holder.Id; identity = $holderIdentity; commit = $commit; token = [guid]::NewGuid().ToString() } | ConvertTo-Json -Compress
    [IO.File]::WriteAllText($lockFile, $holderBody, [Text.UTF8Encoding]::new($false))
    $running = Start-Running-Job 'owner-death'; $job = $running.Job; $id = $running.Id
    Stop-Process -Id $holder.Id -Force
    $clock = [Diagnostics.Stopwatch]::StartNew(); $rec = $null
    while ($clock.Elapsed.TotalSeconds -lt 300) { $rec = Read-Receipt $id; if ($rec -and (Field $rec 'status') -notin @('RUNNING', 'QUEUED')) { break }; Start-Sleep -Seconds 2 }
    Start-Sleep -Seconds 3
    $brokerPid = (Broker-Process)[0].ProcessId
    $left = @(Descendants $brokerPid | Where-Object { $_.Name -in @('cargo.exe', 'rustc.exe') })
    $null = Finish-Job $job 600000
    # The dead holder's lock is the broker's to judge; the next job runs under this process's own lock again.
    [IO.File]::WriteAllText($lockFile, $lockBody, [Text.UTF8Encoding]::new($false))
    $next = Run-Job $leaf @('check', '-p', 'rk-leaf', '--locked')
    $ok = $rec -and (Field $rec 'status') -ne 'SUCCEEDED' -and @($left).Count -eq 0 -and $next.Exit -eq 0
    Note 'owner-death' $ok "lock holder of $id killed: receipt $(Field $rec 'status') ($(Field $rec 'reason')), reap $(Field (Field $rec 'reap') 'status'); cargo/rustc left: $(@($left).Count); next job $($next.Id) exit $($next.Exit)"
} catch { Note 'owner-death' $false $_.Exception.Message }
finally { if ($holder -and -not $holder.HasExited) { Stop-Process -Id $holder.Id -Force -ErrorAction SilentlyContinue } }

Remove-Item -LiteralPath $lockFile -Force -ErrorAction SilentlyContinue
$report.endedAt = (Get-Date -AsUTC -Format o)
$passed = @($report.cases.Values | Where-Object { $_.Contains('verdict') -and $_['verdict'] -eq 'pass' }).Count
$report.passed = $passed; $report.of = 7
$report | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath (Join-Path $Out 'report.json') -Encoding utf8NoBOM
Write-Output "$passed of 7 probe cases pass; report $(Join-Path $Out 'report.json')"
exit $(if ($passed -eq 7) { 0 } else { 1 })
