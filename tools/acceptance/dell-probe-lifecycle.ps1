function Get-DellLifecycleScanCompletions {
  param([Parameter(Mandatory)][AllowEmptyString()][string]$Content)
  # Only terminal scan rows emitted by this gate count; repeated status text,
  # output bytes, broker chatter & duplicate row IDs never renew a deadline.
  $rows = @{}
  $pattern = '(?m)^(?<at>\d{4}-\d{2}-\d{2}T[0-9:.]+Z) rightkit-gate: \[(?<ordinal>\d+)/(?<total>\d+)\] (?<status>cached-fail|cached|pass|fail|skipped|skip)\s+(?<id>\S+) \([^\r\n]*\)'
  foreach ($match in [regex]::Matches($Content, $pattern)) {
    $ordinal = [int]$match.Groups['ordinal'].Value
    $total = [int]$match.Groups['total'].Value
    if ($ordinal -lt 1 -or $ordinal -gt $total) { throw 'Invalid lifecycle scan completion ordinal' }
    $id = $match.Groups['id'].Value
    $key = "$total`:$id"
    if (!$rows.ContainsKey($key)) {
      $rows[$key] = @{ at = $match.Groups['at'].Value; ordinal = $ordinal; total = $total
        id = $id; status = $match.Groups['status'].Value }
    }
  }
  return $rows
}

function Invoke-DellProbeLifecycle {
  param([Parameter(Mandatory)] $Context)

  $ErrorActionPreference = 'Stop'
  $root = Join-Path $Context.RunRoot 'lifecycle'
  New-Item -ItemType Directory -Path $root | Out-Null
  $handles = [Collections.Generic.List[Diagnostics.Process]]::new()
  $owned = [Collections.Generic.HashSet[string]]::new()
  $requestOwners = @{}
  $batches = [Collections.Generic.List[hashtable]]::new()
  $labels = $Context.RunNonce.Substring(0, 12)
  $batchLogs = Split-Path -Parent $Context.BatchPath
  $git = (Get-Command git.exe -CommandType Application | Select-Object -First 1).Source
  $bash = Join-Path (Split-Path -Parent (Split-Path -Parent $git)) 'bin/bash.exe'
  if (-not (Test-Path -LiteralPath $bash -PathType Leaf)) {
    throw "Lifecycle probe requires Git for Windows bash.exe beside $git"
  }
  $node = (Get-Command node.exe -CommandType Application | Select-Object -First 1).Source
  $snapshotModule = Join-Path $Context.GateRoot 'node_modules/@rightkit/release/snapshot.mjs'
  $keyProgram = @'
import { realpathSync } from "node:fs";
import { pathToFileURL } from "node:url";
const { keyPath, repoKey } = await import(pathToFileURL(process.argv[1]).href);
const primary = realpathSync.native(process.argv[2]);
console.log(JSON.stringify({ primary, key: repoKey(keyPath(primary)) }));
'@
  $fixtureIdentity = & $node --input-type=module --eval $keyProgram $snapshotModule $Context.FixtureRoot
  if ($LASTEXITCODE -ne 0) { throw 'Could not derive installed gate fixture snapshot identity' }
  $fixtureIdentity = $fixtureIdentity | ConvertFrom-Json -AsHashtable
  if ($fixtureIdentity.key -cnotmatch '^[a-f0-9]{16}$') { throw 'Invalid installed gate fixture snapshot key' }
  $snapshot = Join-Path $Context.ManagedRoot "snapshots/$($fixtureIdentity.key)"
  $lockFile = "$snapshot.lock"
  if ($Context.FixtureCancelCommit -cnotmatch '^[a-f0-9]{40}$' -or
      $Context.FixtureCommit -cnotmatch '^[a-f0-9]{40}$' -or $Context.FixtureCancelCommit -ceq $Context.FixtureCommit) {
    throw 'Lifecycle probe requires distinct exact fixture commits for explicit cancellation & owner death'
  }
  function Save-LifecycleEvidence($Name, $Value) {
    $path = Join-Path $root "$Name.json"
    $tmp = "$path.$([Guid]::NewGuid().ToString('N')).tmp"
    $json = ConvertTo-Json -InputObject $Value -Depth 50
    [IO.File]::WriteAllText($tmp, $json)
    try {
      $deadline = [Diagnostics.Stopwatch]::StartNew()
      while ($true) {
        try { [IO.File]::Move($tmp, $path, $true); break }
        catch [IO.IOException] {
          if ($deadline.Elapsed.TotalSeconds -ge 5) { throw }
          Start-Sleep -Milliseconds 100
        }
      }
    } finally {
      if ([IO.File]::Exists($tmp)) { [IO.File]::Delete($tmp) }
    }
  }

  function ConvertTo-LifecycleNativePath([string] $Path) {
    return $Path.Replace('/', '\').Replace('\\?\', '').TrimEnd('\')
  }

  function Start-LifecycleProcess($File, [string[]] $Arguments, $TempRoot) {
    $start = [Diagnostics.ProcessStartInfo]::new($File)
    foreach ($arg in $Arguments) { $start.ArgumentList.Add($arg) }
    $start.WorkingDirectory = $Context.FixtureRoot
    $start.UseShellExecute = $false
    $start.CreateNoWindow = $true
    $start.RedirectStandardOutput = $true
    $start.RedirectStandardError = $true
    foreach ($key in @($start.Environment.Keys)) {
      if ($key -match '^(RIGHTKIT|RUSTRIGHT|RK_GATE)_' -or $key -in @('NODE_OPTIONS', 'NODE_PATH')) {
        [void]$start.Environment.Remove($key)
      }
    }
    if ($TempRoot) {
      foreach ($key in @('TMPDIR', 'TMP', 'TEMP')) { $start.Environment[$key] = $TempRoot }
    }
    $process = [Diagnostics.Process]::Start($start)
    $handles.Add($process)
    return @{ Process = $process; Stdout = $process.StandardOutput.ReadToEndAsync(); Stderr = $process.StandardError.ReadToEndAsync() }
  }

  function Finish-LifecycleProcess($Run, $Seconds, $Name) {
    if (-not $Run.Process.WaitForExit($Seconds * 1000)) {
      if (-not $Run.ContainsKey('Gate')) {
        $Run.Process.Kill()
        [void]$Run.Process.WaitForExit(5000)
      }
      throw "$Name timed out after ${Seconds}s"
    }
    $stdout = $Run.Stdout.GetAwaiter().GetResult()
    $stderr = $Run.Stderr.GetAwaiter().GetResult()
    $record = @{ exitCode = $Run.Process.ExitCode; stdout = $stdout; stderr = $stderr }
    Save-LifecycleEvidence $Name $record
    return $record
  }

  function Finish-LifecycleDrain($Run, $Name) {
    $noProgressSeconds = 300
    $overallSeconds = 900
    $clock = [Diagnostics.Stopwatch]::StartNew()
    $idle = [Diagnostics.Stopwatch]::StartNew()
    $file = Get-Item -LiteralPath $Run.Log
    $creation = $file.CreationTimeUtc
    $length = $file.Length
    $seen = Get-DellLifecycleScanCompletions (Get-Content -LiteralPath $Run.Log -Raw)
    Save-LifecycleEvidence "$Name-drain" @{ state = 'waiting'; noProgressSeconds = $noProgressSeconds
      overallSeconds = $overallSeconds; initialCompletedRows = $seen.Count; completedRows = $seen.Count }
    while (!$Run.Process.WaitForExit(200)) {
      $file = Get-Item -LiteralPath $Run.Log
      if ($file.CreationTimeUtc -ne $creation -or $file.Length -lt $length) { throw "$Name drain log rotated or shrank" }
      $length = $file.Length
      $completed = Get-DellLifecycleScanCompletions (Get-Content -LiteralPath $Run.Log -Raw)
      $newRows = @($completed.Keys | Where-Object { !$seen.ContainsKey($_) })
      if ($newRows.Count) {
        foreach ($key in $newRows) { $seen[$key] = $completed[$key] }
        $idle.Restart()
        Save-LifecycleEvidence "$Name-drain" @{ state = 'waiting'; elapsedSeconds = $clock.Elapsed.TotalSeconds
          noProgressSeconds = $noProgressSeconds; overallSeconds = $overallSeconds
          completedRows = $seen.Count; newlyCompleted = @($newRows | ForEach-Object { $seen[$_] }) }
      }
      if ($idle.Elapsed.TotalSeconds -ge $noProgressSeconds -or $clock.Elapsed.TotalSeconds -ge $overallSeconds) {
        Save-LifecycleEvidence "$Name-drain" @{ state = 'timeout'; elapsedSeconds = $clock.Elapsed.TotalSeconds
          idleSeconds = $idle.Elapsed.TotalSeconds; noProgressSeconds = $noProgressSeconds
          overallSeconds = $overallSeconds; completedRows = $seen.Count }
        throw "$Name drain exceeded ${noProgressSeconds}s without a new completed scan or ${overallSeconds}s overall"
      }
    }
    $record = Finish-LifecycleProcess $Run 1 $Name
    Save-LifecycleEvidence "$Name-drain" @{ state = 'exited'; elapsedSeconds = $clock.Elapsed.TotalSeconds
      noProgressSeconds = $noProgressSeconds; overallSeconds = $overallSeconds; completedRows = $seen.Count
      exitCode = $record.exitCode }
    return $record
  }

  function Save-LifecycleCase($Name) {
    $row = [PSCustomObject]@{ name = $Name; status = 'PASS'; evidence = $root }
    Save-LifecycleEvidence "$Name-case" $row
    return $row
  }

  function Invoke-LifecycleClient([string[]] $Arguments, $Name) {
    $run = Start-LifecycleProcess $Context.ClientPath $Arguments $null
    $result = Finish-LifecycleProcess $run 10 $Name
    $lastLine = @($result.stdout.Trim() -split '\r?\n')[-1]
    if (-not $lastLine.StartsWith('{')) { throw "Installed rustright $($Arguments -join ' ') produced no response ($Name)" }
    return $lastLine | ConvertFrom-Json -AsHashtable
  }

  function Start-LifecycleGate($Stage, $Commit, $Name) {
    $label = "dell-probe-$labels-$Name"
    # Refuse reuse or redirected ancestors: only this newly created empty directory
    # can establish provenance for the installed gate's native request pointers.
    $tempRoot = Join-Path $root "$label-temp"
    $ancestor = [IO.DirectoryInfo]::new($root)
    while ($ancestor) {
      if ($ancestor.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Lifecycle temp ancestor is a reparse point' }
      $ancestor = $ancestor.Parent
    }
    if (Test-Path -LiteralPath $tempRoot) { throw 'Lifecycle private temp directory already exists' }
    New-Item -ItemType Directory -Path $tempRoot -ErrorAction Stop | Out-Null
    if (@(Get-ChildItem -LiteralPath $tempRoot -Force).Count) { throw 'Lifecycle private temp directory is not empty' }
    $cursor = New-LifecycleCursor
    $run = Start-LifecycleProcess $bash @($Context.BatchPath, '--gate-commit', $Context.GateCommit,
      '--repo', $Context.FixtureRoot, "--$Stage", $Commit, $label, $Context.AdmissionReceipt) $tempRoot
    $run.Tag = $label
    $run.Log = Join-Path $batchLogs "batch-$label.log"
    $run.Gate = $null
    $run.Cursor = $cursor
    $run.Commit = $Commit
    $run.TempRoot = $tempRoot
    $run.TempCreated = (Get-Item -LiteralPath $tempRoot).CreationTimeUtc
    $run.VerifiedRequests = @{}
    $batches.Add($run)
    return $run
  }

  function Read-LifecycleJson($Path) {
    if (Test-Path -LiteralPath $Path -PathType Leaf) { return Get-Content -LiteralPath $Path -Raw | ConvertFrom-Json -AsHashtable -DateKind String }
  }

  function Get-LifecycleOwnedGate($Run, $Owner) {
    if ($Owner.pid -lt 1 -or $Owner.identity -cnotmatch "^win32:$($Owner.pid):[0-9]+$" -or
        [string]::IsNullOrEmpty($Owner.token)) { throw 'Fixture lock has no Windows owner identity' }
    $gate = [Diagnostics.Process]::GetProcessById($Owner.pid)
    [void]$gate.Handle
    $handles.Add($gate)
    $birth = [DateTimeOffset]::new($gate.StartTime.ToUniversalTime()).ToUnixTimeMilliseconds()
    if ($Owner.identity -cne "win32:$($gate.Id):$birth" -or $gate.HasExited) { throw 'Snapshot lock does not bind the observed live gate process' }
    $candidate = Get-CimInstance Win32_Process -Filter "ProcessId=$($gate.Id)" -OperationTimeoutSec 3
    # Supervisor launches [native node, exact installed script, ...]. Accept only
    # that canonical Windows command shape: no -e/-r/options before argv[1], no
    # lookalike script suffix, & no script path embedded in another argument.
    $nativeNode = ConvertTo-LifecycleNativePath $node
    $nativeGate = ConvertTo-LifecycleNativePath $Context.GatePath
    $nodeArg = '"' + [regex]::Escape($nativeNode) + '"'
    if ($nativeNode -notmatch '\s') { $nodeArg = '(?:' + $nodeArg + '|' + [regex]::Escape($nativeNode) + ')' }
    $gateArg = '"' + [regex]::Escape($nativeGate) + '"'
    if ($nativeGate -notmatch '\s') { $gateArg = '(?:' + $gateArg + '|' + [regex]::Escape($nativeGate) + ')' }
    $invocation = '^' + $nodeArg + '\s+' + $gateArg + '(?:\s|$)'
    if (-not $candidate -or -not $candidate.CommandLine -or -not $candidate.ExecutablePath -or
        (ConvertTo-LifecycleNativePath $candidate.ExecutablePath) -ine $nativeNode -or
        (ConvertTo-LifecycleNativePath $gate.MainModule.FileName) -ine $nativeNode -or
        (ConvertTo-LifecycleNativePath $candidate.CommandLine) -notmatch $invocation) {
      throw 'Snapshot owner is not running the admitted installed gate entry'
    }
    for ($depth = 0; $candidate -and $depth -lt 6; $depth++) {
      if ($candidate.ParentProcessId -eq $Run.Process.Id -and -not $Run.Process.HasExited) {
        $Run.VerifiedOwner = $Owner.Clone()
        return $gate
      }
      $parent = Get-CimInstance Win32_Process -Filter "ProcessId=$($candidate.ParentProcessId)" -OperationTimeoutSec 3
      if ($parent -and $parent.CreationDate -ge $candidate.CreationDate) { break }
      $candidate = $parent
    }
    throw 'Snapshot owner is not a descendant of this probe batch'
  }

  # Read recent broker events from a filesystem cursor. Refuse rotation/truncation during
  # a case so a new file or partial JSON cannot silently erase its attribution evidence.
  function Read-LifecycleEvents($Cursor) {
    $file = Get-Item -LiteralPath $Context.EventsPath
    if ($file.CreationTimeUtc -ne $Cursor.Creation -or $file.Length -lt $Cursor.Offset) { throw 'Broker event log rotated during lifecycle proof' }
    $stream = [IO.File]::Open($file.FullName, 'Open', 'Read', [IO.FileShare]::ReadWrite -bor [IO.FileShare]::Delete)
    try {
      [void]$stream.Seek($Cursor.Offset, [IO.SeekOrigin]::Begin)
      $reader = [IO.StreamReader]::new($stream)
      $lines = $reader.ReadToEnd() -split "`n"
      for ($line = 0; $line -lt $lines.Count - 1; $line++) {
        if ($lines[$line].Trim()) { $lines[$line] | ConvertFrom-Json -AsHashtable -DateKind String }
      }
    } finally { $stream.Dispose() }
  }

  function Register-LifecycleRequests($Run) {
    $private = Get-Item -LiteralPath $Run.TempRoot
    if ($private.CreationTimeUtc -ne $Run.TempCreated -or
        ($private.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Lifecycle private temp directory changed identity' }
    # Keep previously verified pointers after the gate deletes them on completion.
    # No fresh request is owned until the exact PID/birth/snapshot ancestry binds.
    if (-not $Run.ContainsKey('VerifiedOwner')) { return @() }
    $queued = @(Read-LifecycleEvents $Run.Cursor | Where-Object { $_['type'] -ceq 'QUEUED' })
    $verified = $Run.VerifiedRequests.Clone()
    foreach ($directory in @(Get-ChildItem -LiteralPath $Run.TempRoot -Force -Filter 'rk-scanreq-*')) {
      if (-not $directory.PSIsContainer -or ($directory.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
          $directory.CreationTimeUtc -lt $Run.Process.StartTime.ToUniversalTime()) { throw 'Ambiguous native request directory' }
      $path = Join-Path $directory.FullName 'request.json'
      if (-not (Test-Path -LiteralPath $path)) { continue }
      $file = Get-Item -LiteralPath $path
      if ($file.PSIsContainer -or ($file.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Ambiguous native request pointer' }
      $ref = Read-LifecycleJson $path
      if ($ref.schema -cne 'rustright.request-ref.v1' -or
          $ref.requestId -cnotmatch '^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$' -or
          [DateTimeOffset]::Parse($ref.submittedAt).UtcDateTime -lt $Run.Process.StartTime.ToUniversalTime()) {
        throw 'Invalid native request pointer identity'
      }
      $matches = @($queued | Where-Object { $_['id'] -ceq $ref.requestId })
      if ($matches.Count -eq 0) { continue } # Atomic pointer may precede flushed QUEUED log.
      if ($matches.Count -ne 1) { throw 'Ambiguous native request QUEUED evidence' }
      $event = $matches[0]
      $workspace = ConvertTo-LifecycleNativePath ([string]$event['workspace'])
      # The client records its submitted working directory inside the locked snapshot.
      # The broker records the primary repository in QUEUED for the same request ID.
      $submitted = ConvertTo-LifecycleNativePath ([string]$ref.workspace)
      $snapshotRoot = ConvertTo-LifecycleNativePath $snapshot
      if ([DateTimeOffset]::Parse($event.at).UtcDateTime -lt $Run.Process.StartTime.ToUniversalTime() -or
          $workspace -ine (ConvertTo-LifecycleNativePath $fixtureIdentity.primary) -or
          ![IO.Path]::IsPathFullyQualified($submitted) -or
          !(Test-DellWarmPathWithin $snapshotRoot $submitted)) {
        throw 'Native request pointer does not bind the post-start fixture broker request'
      }
      if (($verified.ContainsKey($ref.requestId) -and $verified[$ref.requestId].path -cne $path) -or
          ($requestOwners.ContainsKey($ref.requestId) -and $requestOwners[$ref.requestId] -cne $Run.Tag)) {
        throw 'Duplicate native request pointer ownership'
      }
      $verified[$ref.requestId] = @{ path = $path; reference = $ref; queued = $event; owner = $Run.VerifiedOwner }
    }
    # Publish only after the complete pointer set passed validation.
    $workload = @($verified.Values | ForEach-Object { $_.queued })
    if ($verified.Count -gt $Run.VerifiedRequests.Count) {
      $Run.VerifiedRequests = $verified
      foreach ($id in $verified.Keys) { $requestOwners[$id] = $Run.Tag; [void]$owned.Add($id) }
      Save-LifecycleEvidence "$($Run.Tag)-native-request-evidence" @($verified.Values)
      Save-LifecycleEvidence "$($Run.Tag)-owned-requests" $workload
    }
    return $workload
  }

  function Open-LifecycleProcess($ProcessId) {
    try {
      $process = [Diagnostics.Process]::GetProcessById($ProcessId)
      [void]$process.Handle
      $handles.Add($process)
      if (-not $process.HasExited) { return $process }
    } catch [ArgumentException] { return }
  }

  function Find-SlowBuildChild($Cargo) {
    foreach ($process in [Diagnostics.Process]::GetProcessesByName('build-script-build')) {
      try {
        if ($process.HasExited -or $process.MainModule.FileName -notmatch '[/\\]rk-slow-[a-f0-9]+[/\\]build-script-build\.exe$') { continue }
        $leaf = Get-CimInstance Win32_Process -Filter "ProcessId=$($process.Id)" -OperationTimeoutSec 3
        $node = $leaf
        for ($n = 0; $node -and $n -lt 12; $n++) {
          if ($node.ParentProcessId -eq $Cargo.Id -and !$Cargo.HasExited -and
              $node.CreationDate.ToUniversalTime() -ge $Cargo.StartTime.ToUniversalTime()) { return $leaf }
          $parent = Get-CimInstance Win32_Process -Filter "ProcessId=$($node.ParentProcessId)" -OperationTimeoutSec 3
          if (!$parent -or $parent.CreationDate -gt $node.CreationDate) { break }
          $node = $parent
        }
      } catch [InvalidOperationException] { continue }
      finally { $process.Dispose() }
    }
  }

  function Wait-LifecycleWork($Run, $Cursor, $Commit, $Name) {
    $clock = [Diagnostics.Stopwatch]::StartNew()
    $idle = [Diagnostics.Stopwatch]::StartNew()
    $length = 0
    $processes = @{}
    do {
      if (Test-Path -LiteralPath $Run.Log) {
        $currentLength = (Get-Item -LiteralPath $Run.Log).Length
        if ($currentLength -gt $length) {
          $length = $currentLength
          $idle.Restart()
        }
      }
      if ($Run.Process.HasExited) {
        [void](Finish-LifecycleProcess $Run 1 "$Name-batch")
        throw "$Name batch exited before reaching the fixture's slow build script; see $($Run.Log)"
      }
      $owner = Read-LifecycleJson $lockFile
      if ($owner -and $owner.commit -ceq $Commit -and -not $Run.Gate -and
          !($Run.ContainsKey('PriorToken') -and $owner.token -ceq $Run.PriorToken)) { $Run.Gate = Get-LifecycleOwnedGate $Run $owner }
      if ($Run.Gate -and $Name -ceq 'cancel' -and !$Run.ContainsKey('Competitor')) {
        $Run.Competitor = Start-LifecycleGate check $Commit 'competitor'
      }
      $events = @(Read-LifecycleEvents $Cursor)
      $queued = @(Register-LifecycleRequests $Run)
      if ($Run.Gate -and $owner -and $owner.pid -eq $Run.Gate.Id) {
        foreach ($queuedJob in $queued) {
          $command = $queuedJob.command -join ' '
          if ($command -notmatch '\brk-slow\b' -or $command -notmatch '--features(?:=|\s+)[^\s]*\bslow\b') { continue }
          $started = $events | Where-Object { $_['type'] -ceq 'STARTED' -and $_['id'] -ceq $queuedJob.id } | Select-Object -Last 1
          if (-not $started) { continue }
          $cargo = $processes[$queuedJob.id]
          if (-not $cargo) {
            $cargo = Open-LifecycleProcess $started.pid
            if (-not $cargo) { continue }
            $processes[$queuedJob.id] = $cargo
          }
          if ($cargo.HasExited) { continue }
          $child = Find-SlowBuildChild $cargo
          if (-not $child) { continue }
          $leaf = Open-LifecycleProcess $child.ProcessId
          if (-not $leaf -or $cargo.HasExited -or $Run.Gate.HasExited -or
              $leaf.StartTime.ToUniversalTime() -lt $cargo.StartTime.ToUniversalTime()) { continue }
          $active = Invoke-LifecycleClient @('status', $queuedJob.id) "$Name-running-status"
          if ($active.id -cne $queuedJob.id -or $active.state -cne 'RUNNING') { throw "$Name fixture exited before a live broker status could be observed" }
          $requestEvidence = $Run.VerifiedRequests[$queuedJob.id]
          Save-LifecycleEvidence "$Name-before" @{ owner = $owner; request = $requestEvidence; queue = $queuedJob; start = $started; cargoBirth = $cargo.StartTime.ToUniversalTime(); leaf = $leaf.Id; leafBirth = $leaf.StartTime.ToUniversalTime(); leafImage = $child.ExecutablePath }
          return @{ Id = $queuedJob.id; Owner = $owner; Request = $requestEvidence; Gate = $Run.Gate; Cargo = $cargo; Leaf = $leaf }
        }
      }
      Start-Sleep -Milliseconds 200
    } while ($idle.Elapsed.TotalSeconds -lt 300 -and $clock.Elapsed.TotalMinutes -lt 15)
    throw "$Name never reached an independently observed slow build-script process; see $($Run.Log)"
  }

  function Confirm-LifecycleTerminal($Work, $Reason, $Name) {
    $path = Join-Path $Context.ReceiptsDir "$($Work.Id).json"
    $clock = [Diagnostics.Stopwatch]::StartNew()
    do {
      $receipt = Read-LifecycleJson $path
      if ($receipt) { break }
      Start-Sleep -Milliseconds 200
    } while ($clock.Elapsed.TotalSeconds -lt 30)
    if (-not $receipt) { throw "$Name has no durable broker receipt for $($Work.Id)" }
    Copy-Item -LiteralPath $path -Destination (Join-Path $root "$Name-receipt.json")
    $status = Invoke-LifecycleClient @('status', $Work.Id) "$Name-terminal-status"
    if ($Work.Request.reference.requestId -cne $Work.Id -or $Work.Request.queued.id -cne $Work.Id -or
        $Work.Request.owner.identity -cne $Work.Owner.identity -or $Work.Request.owner.token -cne $Work.Owner.token -or
        $receipt.id -cne $Work.Id -or $status.id -cne $Work.Id -or $status.state -cne 'CANCELLED' -or
        $receipt.state -cne 'CANCELLED' -or $receipt.cancellation.source -cne $Reason -or
        $receipt.gate.commit -cne $Work.Owner.commit -or $receipt.processOwnership.pid -ne $Work.Cargo.Id -or
        $receipt.processOwnership.startTimeMs -ne [DateTimeOffset]::new($Work.Cargo.StartTime.ToUniversalTime()).ToUnixTimeMilliseconds() -or
        -not $receipt.terminalAt -or $receipt.reap.status -cne 'REAPED' -or $receipt.reap.reaped -ne $true -or
        $receipt.provenance.payload.descendants.status -cne 'tree-contained' -or
        -not $Work.Cargo.WaitForExit(5000) -or -not $Work.Leaf.WaitForExit(5000)) {
      throw "$Name failed terminal cancellation, provenance, gate binding or Windows process-tree evidence"
    }
    Save-LifecycleEvidence "$Name-windows-exit" @{ rootPid = $Work.Cargo.Id; childPid = $Work.Leaf.Id; rootExit = $Work.Cargo.ExitTime.ToUniversalTime(); childExit = $Work.Leaf.ExitTime.ToUniversalTime() }
  }

  function New-LifecycleCursor {
    $file = Get-Item -LiteralPath $Context.EventsPath
    return @{ Offset = $file.Length; Creation = $file.CreationTimeUtc }
  }

  $results = @()
  $lifecycleComplete = $false
  try {
    $priorOwner = Read-LifecycleJson $lockFile
    if ($priorOwner) {
      Save-LifecycleEvidence 'initial-snapshot-lock' $priorOwner
    }
    $cursor = New-LifecycleCursor
    $cancelBatch = Start-LifecycleGate compile $Context.FixtureCancelCommit 'cancel'
    if ($priorOwner) { $cancelBatch.PriorToken = $priorOwner.token }
    $cancel = Wait-LifecycleWork $cancelBatch $cursor $Context.FixtureCancelCommit 'cancel'
    if ($priorOwner -and (Get-Content -LiteralPath $cancelBatch.Log -Raw) -notmatch
        [regex]::Escape("reclaimed from $($priorOwner.identity)")) { throw 'No sealed gate proof of prior lock reclaim' }
    $competitor = $cancelBatch.Competitor
    $denied = Finish-LifecycleProcess $competitor 65 'competitor-batch'
    $deniedLog = Get-Content -LiteralPath $competitor.Log -Raw
    Copy-Item -LiteralPath $competitor.Log -Destination (Join-Path $root 'competitor-gate.log')
    $held = Read-LifecycleJson $lockFile
    if ($denied.exitCode -eq 0 -or $deniedLog -notmatch [regex]::Escape("snapshot is held by $($cancel.Owner.identity)") -or
        $held.token -cne $cancel.Owner.token -or $cancel.Gate.HasExited -or $cancel.Cargo.HasExited -or $cancel.Leaf.HasExited) {
      throw 'Concurrent gate did not refuse while the original snapshot owner & its build process were still active'
    }
    $results += Save-LifecycleCase 'concurrency'
    $cancelReply = Invoke-LifecycleClient @('cancel', $cancel.Id) 'cancel-reply'
    if ($cancelReply.type -cne 'CANCEL_REQUESTED' -or $cancelReply.id -cne $cancel.Id -or $cancelReply.accepted -ne $true) {
      throw 'Installed broker did not acknowledge cancellation of the owned fixture request'
    }
    Confirm-LifecycleTerminal $cancel 'USER_CANCEL' 'cancel'
    $results += Save-LifecycleCase 'cancellation'
    [void](Finish-LifecycleDrain $cancelBatch 'cancel-batch')
    if (Test-Path -LiteralPath $lockFile) { throw 'Cancelled gate batch exited without releasing its snapshot lock' }

    $cursor = New-LifecycleCursor
    $deathBatch = Start-LifecycleGate compile $Context.FixtureCommit 'owner-death'
    $death = Wait-LifecycleWork $deathBatch $cursor $Context.FixtureCommit 'owner-death'
    $current = Read-LifecycleJson $lockFile
    if ($current.token -cne $death.Owner.token -or $current.identity -cne $death.Owner.identity -or
        $death.Gate.HasExited -or $death.Cargo.HasExited -or $death.Leaf.HasExited) {
      throw 'Owner death witness lost its exact live gate owner or running process tree before the fault'
    }
    $death.Gate.Kill()
    if (-not $death.Gate.WaitForExit(5000)) { throw 'Owned gate process did not terminate' }
    Confirm-LifecycleTerminal $death 'GATE_OWNER_LOST' 'owner-death'
    [void](Finish-LifecycleProcess $deathBatch 20 'owner-death-batch')
    $recovery = Start-LifecycleGate check $Context.FixtureCommit 'recovery'
    $recovered = Finish-LifecycleProcess $recovery 120 'recovery-batch'
    $recoveredLog = Get-Content -LiteralPath $recovery.Log -Raw
    Copy-Item -LiteralPath $recovery.Log -Destination (Join-Path $root 'recovery-gate.log')
    if ($recovered.exitCode -ne 0 -or $recoveredLog -notmatch [regex]::Escape("reclaimed from $($death.Owner.identity)") -or
        (Test-Path -LiteralPath $lockFile)) { throw 'Installed gate did not positively reclaim the dead owner snapshot and complete the next Class A' }

    $results += Save-LifecycleCase 'owner-death'
    $lifecycleComplete = $true
  } finally {
    $cleanupFailures = @()
    foreach ($run in $batches) {
      try {
        $ownershipFailure = $null
        $rootAlreadyExited = $run.Process.HasExited
        if (-not $run.Gate -and -not $run.Process.HasExited) {
          $owner = Read-LifecycleJson $lockFile
          if ($owner -and $owner.commit -ceq $run.Commit) {
            # Ownership proof is repeated before any signal. A rejected concurrent
            # batch cannot claim the other batch's lock merely by sharing its commit.
            try { $run.Gate = Get-LifecycleOwnedGate $run $owner } catch {
              # Failure to bind a lock never authorizes signalling its owner.
              # Still finish this retained batch & inspect its native request refs.
              $ownershipFailure = [string]$_
            }
          }
        }
        if ($run.Gate -and -not $run.Gate.HasExited) { $run.Gate.Kill() }
        if (-not $run.Process.HasExited -and -not $run.Process.WaitForExit(8000)) {
          $run.Process.Kill($true)
          if (-not $run.Process.WaitForExit(5000)) { throw 'Batch process did not terminate' }
        }
        Save-LifecycleEvidence "$($run.Tag)-cleanup-processes" @{
          batchPid = $run.Process.Id; batchAlreadyExited = $rootAlreadyExited
          gateTracked = $null -ne $run.Gate; lockOwnershipFailure = $ownershipFailure
          unprovenLockOwnerSignalled = $false
        }
      } catch { $cleanupFailures += "$($run.Tag) ${_}" }
      try {
        # Read independently even when process attribution failed. A dead batch
        # root supplies no authority to reopen or kill a lock's numeric PID.
        [void](Register-LifecycleRequests $run)
      } catch { $cleanupFailures += "$($run.Tag) ${_}" }
    }
    foreach ($id in $owned) {
      try {
        $receiptPath = Join-Path $Context.ReceiptsDir "$id.json"
        $receipt = Read-LifecycleJson $receiptPath
        if (-not $receipt) {
          [void](Invoke-LifecycleClient @('cancel', $id) "cleanup-$id")
          $deadline = [Diagnostics.Stopwatch]::StartNew()
          do {
            $receipt = Read-LifecycleJson $receiptPath
            if ($receipt) { break }
            Start-Sleep -Milliseconds 200
          } while ($deadline.Elapsed.TotalSeconds -lt 30)
        }
        $unspawned = $receipt -and $receipt.ContainsKey('processOwnership') -and $null -eq $receipt.processOwnership -and $null -eq $receipt.reap
        $reaped = $receipt -and $receipt.reap -and $receipt.reap.status -ceq 'REAPED' -and
          $receipt.reap.reaped -eq $true -and $receipt.provenance.payload.descendants.status -ceq 'tree-contained'
        if (-not $receipt -or $receipt.id -cne $id -or -not $receipt.terminalAt -or (-not $unspawned -and -not $reaped)) {
          throw 'Durable terminal process-tree proof is missing'
        }
        Copy-Item -LiteralPath $receiptPath -Destination (Join-Path $root "cleanup-$id-receipt.json")
      } catch { $cleanupFailures += "$id ${_}" }
    }
    foreach ($handle in $handles) { $handle.Dispose() }
    if ($cleanupFailures.Count) {
      Save-LifecycleEvidence 'cleanup-failures' $cleanupFailures
      if ($lifecycleComplete) { throw 'Lifecycle cleanup failed; see lifecycle/cleanup-failures.json' }
    }
  }
  $results
}
