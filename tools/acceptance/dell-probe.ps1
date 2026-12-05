# Step 4 qualification of the installed Dell pair. With no -Execute, only print the cases.
[CmdletBinding()]
param(
    [ValidatePattern('^[0-9a-f]{40}$')][string]$SourceCommit,
    [ValidatePattern('^[0-9a-f]{40}$')][string]$FixtureCommit,
    [ValidatePattern('^[0-9a-f]{40}$')][string]$FixtureCancelCommit,
    [switch]$Execute
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$cases = 'wiring', 'service', 'os-process', 'warm-repeat', 'cancellation', 'concurrency', 'owner-death'
if (-not $Execute) {
    Write-Output ("Dell installed probe cases: " + ($cases -join ', '))
    return
}
if ($env:COMPUTERNAME -ne 'BOGUS-DELL' -or !$SourceCommit -or !$FixtureCommit -or !$FixtureCancelCommit) {
    throw 'Execution requires BOGUS-DELL and exact probe, warm/owner and cancellation fixture revisions.'
}
$managed = 'D:\.rightkit-managed'
$runtime = 'D:\.rustright\runtime'
$seal = '6e7bf75f2bfb86c37b27983e5db36cb17eed2dd0d8041c7a4c30a82a160aceae'
$repo = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
$gateRoot = Join-Path $managed "trusted-gates/candidates/$seal"
$fixture = 'D:\Claude\rk-witness-fixture'
$nonce = [guid]::NewGuid().ToString('N')
$run = Join-Path 'D:\scratch\gate-ready' ("dell-probe-" + $nonce)
$context = @{
    RepoRoot = $repo; RunRoot = $run; ManagedRoot = $managed; GateRoot = $gateRoot
    GatePath = Join-Path $gateRoot 'node_modules/@rightkit/release/bin/rightkit-gate.mjs'
    BrokerPath = Join-Path $runtime 'rustright-broker.exe'; ClientPath = Join-Path $runtime 'rustright.exe'
    FixtureRoot = $fixture; FixtureCommit = $FixtureCommit; FixtureCancelCommit = $FixtureCancelCommit
    BatchPath = 'D:\scratch\gate-ready\run-batch.sh'; AdmissionReceipt = 'dell-step4-qualification'
    RunNonce = $nonce
    GateCommit = 'e8bb36609b8fa747733fbaed6414705143c2b208'; GateVersion = '0.6.60'; GateRun = '44471624895'
    GateArchiveSha256 = 'c4623519a32af02d6842264d3688f82a98283b541a6045578e0b64561de80b17'
    ReceiptsDir = Join-Path $managed 'rightkit-build-control/receipts'
    EventsPath = Join-Path $managed 'rightkit-build-control/logs/events.ndjson'
}
function Assert-Probe([bool]$Condition, [string]$Problem) { if (!$Condition) { throw $Problem } }
function Read-ProbeGit([string]$Root, [string[]]$Words) {
    $value = & git -C $Root @Words
    if ($LASTEXITCODE -ne 0) { throw "git $($Words -join ' ') failed in $Root" }
    return ($value -join "`n")
}
function Confirm-ProbeVerdict([string]$Root, [string]$Commit) {
    $tree = Read-ProbeGit $Root @('rev-parse', "$Commit^{tree}")
    $canonical = (Get-Item -LiteralPath $Root).FullName
    $keyBytes = [Text.Encoding]::UTF8.GetBytes(('\\?\' + $canonical))
    $repoKey = [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData($keyBytes)).Substring(0,16).ToLowerInvariant()
    $path = Join-Path $managed ("class-a-verdicts/class-a-" + $Commit.Substring(0,12) + '-full-root.json')
    $v = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
    Assert-Probe ($v.schema -ceq 'rightkit.class-a-verdict/1' -and $v.commit -ceq $Commit -and $v.tree -ceq $tree -and
        $v.repoKey -ceq $repoKey -and $v.scope -ceq 'full' -and $v.workspace -ceq '.' -and $v.status -ceq 'pass' -and $v.scans.Count -gt 0 -and
        @($v.scans | Where-Object status -cne 'pass').Count -eq 0) "Invalid whole-repository Class A verdict for $Root $Commit"
    return (Get-FileHash -LiteralPath $path).Hash
}
function Get-ProbeProcess {
    $broker = @(Get-CimInstance Win32_Process -Filter "Name='rustright-broker.exe'")
    Assert-Probe ($broker.Count -eq 1) "Expected exactly one live broker, found $($broker.Count)"
    $b = $broker[0]
    Assert-Probe ($b.ExecutablePath -eq $context.BrokerPath -and $b.CommandLine.Trim() -match
        '^"D:\\\.rustright\\runtime\\rustright-broker\.exe"\s+"D:\\\.rightkit-managed\\config\.json"$') 'Live broker image or configuration differs'
    $parent = Get-CimInstance Win32_Process -Filter "ProcessId=$($b.ParentProcessId)"
    Assert-Probe ($parent.ExecutablePath -eq "$env:SystemRoot\System32\wscript.exe" -and
        $parent.CommandLine -match ' //B //NoLogo "D:\\\.rightkit-managed\\broker-launch\.vbs"$') 'Broker is outside installed launcher'
    return [ordered]@{ pid = $b.ProcessId; born = $b.CreationDate.ToUniversalTime().ToString('o'); launcherPid = $b.ParentProcessId }
}
function Read-ProbeDoctor {
    $start = [Diagnostics.ProcessStartInfo]::new($context.ClientPath)
    $start.UseShellExecute = $false
    $start.CreateNoWindow = $true
    $start.RedirectStandardOutput = $true
    foreach ($arg in 'doctor','--json','--no-scan') { $start.ArgumentList.Add($arg) }
    foreach ($key in @($start.Environment.Keys)) {
        if ($key -match '^(RIGHTKIT|RUSTRIGHT)_') { [void]$start.Environment.Remove($key) }
    }
    $p = [Diagnostics.Process]::Start($start)
    try {
        $output = $p.StandardOutput.ReadToEndAsync()
        if (!$p.WaitForExit(60000)) { $p.Kill(); $p.WaitForExit(); throw 'Installed doctor timed out' }
        Assert-Probe ($p.ExitCode -eq 0) "Installed doctor exited $($p.ExitCode)"
        return ($output.GetAwaiter().GetResult() | ConvertFrom-Json)
    } finally { $p.Dispose() }
}
$null = New-Item -ItemType Directory -Path $run
$report = [ordered]@{ kind = 'installed-pair-qualification'; status = 'INCOMPLETE'; source = $SourceCommit
    nonce = $nonce; gateCommit = $context.GateCommit; gateRoot = $gateRoot
    gateRun = $context.GateRun; gateVersion = $context.GateVersion; gateEntry = $context.GatePath
    gateArchiveSha256 = $context.GateArchiveSha256
    fixture = $FixtureCommit; cancellationFixture = $FixtureCancelCommit; seal = $seal; rows = @() }
$sessionProvisioned = $false
$qualificationAdmitted = $false
Write-Output "Evidence: $run"
try {
    Assert-Probe ((Read-ProbeGit $repo @('rev-parse','HEAD')) -ceq $SourceCommit) 'Probe checkout differs from approved commit'
    Assert-Probe (!(Read-ProbeGit $repo @('status','--porcelain','--untracked-files=all'))) 'Probe checkout contains uncommitted changes'
    Assert-Probe (!(Read-ProbeGit $fixture @('status','--porcelain','--untracked-files=all'))) 'Fixture checkout contains uncommitted changes'
    $report.verdicts = @{}
    # The known Dell host-only workload had a complete successful compile on 17 November.
    # Its two new invocations exercise warm reuse without consuming either slow lifecycle fixture.
    $warm = $context.Clone()
    $warm.FixtureRoot = $repo
    $warm.FixtureCommit = 'e0e3dc1689244b7dfa21e2f740ca53135edc78de'
    $report.warmCommit = $warm.FixtureCommit
    $tools = @{
        'run-batch.sh' = '307b26bd6cfb0170f590d97521fc617ed762189dd5177ccc6cf5d8f3a6df7b3c'
        'run-batch-dell.py' = '88d19db564e71a9b3ecc7602700fdfe6063452dca755fca44143eedc05564e04'
        'measure-contract.py' = '6e54f2422a0a5f7fb1b6f60646468ed150b2576d5d81a2fc85e219136f861608'
    }
    foreach ($tool in $tools.Keys) {
        $path = Join-Path (Split-Path -Parent $context.BatchPath) $tool
        Assert-Probe ((Get-FileHash -LiteralPath $path).Hash -eq $tools[$tool]) "Dell supervision tool changed: $path"
    }
    $report.supervision = $tools
    $report.admission = 'dell-step4-qualification'
    $report.brokerContentDigest = '44768b36367f603e4dbcecd6420373328c2ec342b30e90abd0859ed0c8e2571e'
    Assert-Probe ($FixtureCancelCommit -ceq '6e279c1931365ae78958ba775bfb9bcaf82bec4a' -and
        $FixtureCommit -ceq '9da554ea136a70b7a82fb466ca7e00e0fd85ce37') 'Fixture revisions differ from the approved Dell qualification scope'
    foreach ($pair in @(@($repo,$SourceCommit), @($repo,$warm.FixtureCommit), @($fixture,$FixtureCommit), @($fixture,$FixtureCancelCommit))) {
        $report.verdicts[$pair[1]] = Confirm-ProbeVerdict $pair[0] $pair[1]
    }
    $files = @{}
    foreach ($tool in $tools.Keys) {
        $files[(Get-Item (Join-Path (Split-Path -Parent $context.BatchPath) $tool)).FullName] = $tools[$tool]
    }
    foreach ($script in 'dell-probe.ps1','dell-probe-warm.ps1','dell-probe-lifecycle.ps1') {
        $path = (Get-Item (Join-Path $PSScriptRoot $script)).FullName
        $files[$path] = (Get-FileHash -LiteralPath $path).Hash.ToLowerInvariant()
    }
    $token = [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32)).ToLowerInvariant()
    $tokenHash = [Security.Cryptography.SHA256]::HashData([Text.Encoding]::ASCII.GetBytes($token))
    $session = [ordered]@{ schema = 'rightkit.dell-qualification-session/1'; nonce = $nonce
        tokenSha256 = [Convert]::ToHexString($tokenHash).ToLowerInvariant(); ownerPid = $PID
        ownerStartTicks = (Get-Process -Id $PID).StartTime.ToUniversalTime().Ticks
        sourceCommit = $SourceCommit; fixtureCommit = $FixtureCommit; cancellationFixture = $FixtureCancelCommit
        gateSeal = $seal; gateCommit = $context.GateCommit; gateRoot = $gateRoot
        gateRun = $context.GateRun; gateVersion = $context.GateVersion; gateArchiveSha256 = $context.GateArchiveSha256
        brokerContentDigest = $report.brokerContentDigest; files = $files }
    $sessionFile = Join-Path $run 'admission.json'
    $session | ConvertTo-Json -Depth 4 | Set-Content -LiteralPath $sessionFile -Encoding utf8NoBOM
    $env:RK_DELL_QUALIFICATION_SESSION = $sessionFile
    $env:RK_DELL_QUALIFICATION_TOKEN = $token
    $sessionProvisioned = $true
    $admission = & 'C:\Program Files\Git\bin\bash.exe' $context.BatchPath --gate-commit $context.GateCommit --repo $fixture --diagnose --check $context.AdmissionReceipt
    $code = $LASTEXITCODE
    $admitted = $admission -join "`n"
    Assert-Probe ($code -eq 0 -and
        $admitted -match "(?m)^  seal $seal\r?$" -and
        $admitted -match "(?m)^  gate commit $($context.GateCommit)\r?$" -and
        $admitted -match ("(?m)^  entry " + [regex]::Escape($context.GatePath) + "\r?$") -and
        $admitted -match ("(?m)^run-batch: Dell check gate " + [regex]::Escape($context.GateVersion) + "\r?$") -and
        $admitted -match "(?m)^  receipt dell-step4-qualification\r?$") "Installed qualification gate admission failed (exit $code)"
    $report.qualificationAdmission = $admitted
    $qualificationAdmitted = $true
    $m = Get-Content -LiteralPath "$runtime/runtime-manifest.json" -Raw | ConvertFrom-Json
    $readback = Get-Content -LiteralPath "$managed/install-readback.json" -Raw | ConvertFrom-Json
    $config = Get-Content -LiteralPath "$managed/config.json" -Raw | ConvertFrom-Json
    Assert-Probe ($m.sourceRevision -ceq '2d9ef2e75883c6a0f09a92d75e654f2d62b369c1' -and
        $m.contentDigest -ceq '44768b36367f603e4dbcecd6420373328c2ec342b30e90abd0859ed0c8e2571e' -and
        $readback.contentDigest -ceq $m.contentDigest -and $readback.host -ceq $env:COMPUTERNAME -and
        $readback.version -ceq $m.version -and $readback.entry -ceq $m.liveEntry) 'Broker install record differs from approved runtime'
    $image = (Get-FileHash -LiteralPath $context.BrokerPath).Hash.ToLowerInvariant()
    $client = (Get-FileHash -LiteralPath $context.ClientPath).Hash.ToLowerInvariant()
    Assert-Probe ($image -ceq $m.brokerDigest -and $image -ceq $readback.brokerSha256 -and
        $client -ceq $m.clientDigest -and $client -ceq $readback.clientSha256) 'Installed files differ from install record'
    $doctor = Read-ProbeDoctor
    Assert-Probe ($doctor.answeringBroker.answered -eq $true -and
        $doctor.answeringBroker.handshakeRuntime.brokerDigest -ceq $image -and
        $doctor.answeringBroker.statusRuntime.brokerDigest -ceq $image) 'Live doctor identity differs from installed image'
    $roots = $doctor.answeringBroker.roots
    Assert-Probe ($doctor.answeringBroker.rootsOnWire -eq $true -and $roots.dataRoot -eq $managed -and
        $roots.receiptsDir -eq $context.ReceiptsDir -and
        $doctor.roots.declaredByHostConfig.receiptsDir.path -eq $context.ReceiptsDir -and
        (Test-Path -LiteralPath $context.ReceiptsDir -PathType Container)) 'Answering broker receipt store differs from resolved host roots'
    $report.receiptRoots = @{ rawConfig = $config.broker.receiptsDir; answeringBroker = $roots.receiptsDir }
    $report.rows += @{name='wiring';status='PASS'; broker=$image; client=$client; revision=$m.sourceRevision}
    $task = Get-ScheduledTask -TaskName $m.liveEntry -TaskPath '\'
    Assert-Probe ($task.State -eq 'Running' -and @($task.Actions).Count -eq 1 -and
        $task.Actions[0].Execute -eq "$env:SystemRoot\System32\wscript.exe" -and
        $task.Actions[0].Arguments -eq '//B //NoLogo "D:\.rightkit-managed\broker-launch.vbs"') 'Scheduled broker task differs from installed launch action'
    $report.rows += @{name='service';status='PASS';task=$task.TaskName;state=[string]$task.State}
    $before = Get-ProbeProcess
    $report.rows += @{name='os-process';status='PASS';process=$before}
    . (Join-Path $PSScriptRoot 'dell-probe-warm.ps1')
    . (Join-Path $PSScriptRoot 'dell-probe-lifecycle.ps1')
    # Any failed case returns immediately through owned-session close/rollback.
    $report.rows += @(Invoke-DellProbeLifecycle -Context $context)
    $report.rows += @(Invoke-DellProbeWarm -Context $warm)
    $after = Get-ProbeProcess
    Assert-Probe ($after.pid -eq $before.pid -and $after.born -eq $before.born) 'Broker restarted during probe'
    Assert-Probe ($report.rows.Count -eq $cases.Count) 'Probe returned an incomplete or duplicate case list'
    foreach ($case in $cases) {
        Assert-Probe (@($report.rows | Where-Object { $_.name -ceq $case -and $_.status -ceq 'PASS' }).Count -eq 1) "Missing passing case: $case"
    }
    $report.status = 'PASS'
} catch {
    $report.error = $_.Exception.Message
    $report.failurePhase = if ($qualificationAdmitted) { 'qualification' } else { 'pre-session' }
    # Preserve independently proved cases even if a later drain or case fails.
    foreach ($case in @('concurrency', 'cancellation', 'owner-death')) {
        $casePath = Join-Path $run "lifecycle/$case-case.json"
        if (!(Test-Path -LiteralPath $casePath -PathType Leaf)) { continue }
        try {
            $row = Get-Content -LiteralPath $casePath -Raw | ConvertFrom-Json
            Assert-Probe ($row.name -ceq $case -and $row.status -ceq 'PASS' -and
                $row.evidence -ceq (Join-Path $run 'lifecycle')) 'Lifecycle case evidence binding differs'
            if (!@($report.rows | Where-Object { $_.name -ceq $case }).Count) { $report.rows += $row }
        } catch { $report.lifecycleRowEvidenceError = $_.Exception.Message }
    }
    throw
} finally {
    # A failed probe closes only its own token-bound qualification session.
    # PASS retains its one post-probe compile claim for the root supervisor.
    if ($report.status -cne 'PASS' -and $sessionProvisioned) {
        try {
            $end = & 'C:\Program Files\Git\bin\bash.exe' $context.BatchPath --qualification-end 2>&1
            $endCode = $LASTEXITCODE
            $report.qualificationEnd = @{ exitCode = $endCode; output = ($end -join "`n") }
            if ($endCode -ne 0) { throw "Qualification session close failed (exit $endCode)" }
        } catch { $report.qualificationEndError = $_.Exception.Message }
    }
    Remove-Item Env:RK_DELL_QUALIFICATION_SESSION,Env:RK_DELL_QUALIFICATION_TOKEN -ErrorAction SilentlyContinue
    $report | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath "$run/probe.json" -Encoding utf8NoBOM
}
