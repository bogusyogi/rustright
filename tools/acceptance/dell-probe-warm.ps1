function Test-DellWarmPathWithin {
  param([string]$Root, [string]$Path)
  if (![IO.Path]::IsPathFullyQualified($Path)) { return $false }
  $base = [IO.Path]::GetFullPath(($Root -replace '^\\\\\?\\', '')).TrimEnd('\', '/')
  $child = [IO.Path]::GetFullPath(($Path -replace '^\\\\\?\\', '')).TrimEnd('\', '/')
  return $child.Equals($base, [StringComparison]::OrdinalIgnoreCase) -or
    $child.StartsWith("$base\", [StringComparison]::OrdinalIgnoreCase)
}

function Get-DellWarmEvidence {
  param($Context, [string]$Label, [string]$Tree)
  $dir = Split-Path -Parent $Context.BatchPath
  $bash = Join-Path $env:ProgramFiles 'Git/bin/bash.exe'
  if (!(Test-Path -LiteralPath $bash -PathType Leaf)) { throw "Git for Windows bash is missing: $bash" }
  $transcript = Join-Path $Context.RunRoot "$Label.batch.log"
  & $bash $Context.BatchPath --gate-commit $Context.GateCommit --repo $Context.FixtureRoot --compile $Context.FixtureCommit $Label $Context.AdmissionReceipt *> $transcript
  if ($LASTEXITCODE -ne 0) { throw "Dell batch $Label exited $LASTEXITCODE. See $transcript" }
  $selected = Get-Content -LiteralPath $transcript -Raw
  $seal = Split-Path -Leaf $Context.GateRoot
  if ($selected -notmatch "(?m)^\s*seal $([regex]::Escape($seal))\s*$" -or
      $selected -notmatch "(?m)^\s*gate commit $([regex]::Escape($Context.GateCommit))\s*$" -or
      $selected -notmatch "(?m)^  entry $([regex]::Escape($Context.GatePath))\r?$" -or
      $selected -notmatch "(?m)^  receipt dell-step4-qualification\r?$" -or
      $selected -notmatch "(?m)^run-batch: Dell compile gate $([regex]::Escape($Context.GateVersion))\r?$") {
    throw "Dell batch $Label did not report the selected qualification gate identity. See $transcript"
  }

  $logPath = Join-Path $dir "batch-$Label.log"
  $gateLog = Get-Content -LiteralPath $logPath -Raw
  $evidenceDir = Join-Path $dir "receipts-$Label"
  $receiptPath = Join-Path $evidenceDir 'gate.json'
  $receipt = Get-Content -LiteralPath $receiptPath -Raw | ConvertFrom-Json -AsHashtable -DateKind String
  if ($receipt -isnot [Collections.IDictionary] -or $receipt['binding'] -isnot [Collections.IDictionary] -or
      $receipt['stages'] -isnot [Collections.IDictionary] -or $receipt.stages['check'] -isnot [Collections.IDictionary] -or
      $receipt.stages['compile'] -isnot [Collections.IDictionary] -or $receipt.stages.compile['snapshot'] -isnot [Collections.IDictionary] -or
      $receipt.stages.compile['outputs'] -isnot [Collections.IDictionary]) { throw "Malformed gate receipt: $receiptPath" }
  if ($receipt['schema'] -cne 'rightkit.gate-receipt/1' -or $receipt['commit'] -cne $Context.FixtureCommit -or
      $receipt.binding['tree'] -cne $Tree -or $receipt.binding['gate'] -cnotmatch '^[0-9a-f]{64}$' -or
      $receipt.binding['executor'] -cne 'broker' -or $receipt.Contains('brokerException') -or
      $receipt.stages.check['ok'] -ne $true -or $receipt.stages.compile['ok'] -ne $true -or
      $receipt.stages.compile.snapshot['tree'] -cne $Tree -or $receipt.stages.compile.snapshot['intactAfter'] -ne $true) {
    throw "Dell batch $Label has no successful broker-bound door receipt for the exact fixture tree. See $receiptPath"
  }
  $outputs = $receipt.stages.compile.outputs
  $outputRoot = Join-Path $Context.ManagedRoot 'rightkit-build-control/ws'
  $paths = @($outputs['dirs'])
  $emptyInventory = $outputs['dirs'] -is [array] -and !$paths.Count -and $outputs['entries'] -eq 0 -and
    $outputs['digest'] -ceq 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855' -and
    $outputs['binaries'] -is [array] -and !$outputs.binaries.Count
  if ($outputs['truncated'] -ne $false -or $outputs['digest'] -cnotmatch '^[0-9a-f]{64}$' -or
      (!$emptyInventory -and ($outputs['entries'] -lt 1 -or !$paths.Count)) -or
      @($paths | Where-Object { !$_ -or !(Test-DellWarmPathWithin $outputRoot $_) -or !(Test-Path -LiteralPath $_ -PathType Container) }).Count) {
    throw "Dell batch $Label has no complete inventory of managed compile outputs. See $receiptPath"
  }

  $coverage = @()
  foreach ($match in [regex]::Matches($gateLog, '(?m)coverage report ([^\r\n]+\.json): [^\r\n]+\(class B\)')) {
    $path = $match.Groups[1].Value
    if (!(Test-DellWarmPathWithin (Join-Path $Context.ManagedRoot 'runs') $path)) { throw "Unexpected Class B coverage path: $path" }
    $report = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json -AsHashtable
    if ($report -isnot [Collections.IDictionary] -or $report['schema'] -cne 'rightkit.gate-coverage/1' -or $report['commit'] -cne $Context.FixtureCommit -or $report['scans'] -isnot [array] -or !@($report['scans']).Count) {
      throw "Malformed or wrongly bound Class B coverage: $path"
    }
    $coverage += @{ path = $path; rows = @($report.scans) }
  }
  $ledgerPath = Join-Path $evidenceDir 'spawn.jsonl'
  $ledger = @(Get-Content -LiteralPath $ledgerPath | Where-Object { $_.Trim() } | ForEach-Object {
    $entry = $_ | ConvertFrom-Json -AsHashtable -DateKind String
    if ($entry -isnot [Collections.IDictionary] -or !$entry['cmd'] -or $entry['args'] -isnot [array]) { throw "Malformed gate spawn entry in $ledgerPath" }
    $entry
  })
  if (!$ledger.Count) { throw "Dell batch $Label has no gate spawn evidence in $ledgerPath" }
  return @{ receipt = $receipt; receiptPath = $receiptPath; coverage = $coverage; ledger = $ledger; ledgerPath = $ledgerPath; log = $gateLog; logPath = $logPath; batchLog = $transcript; emptyInventory = $emptyInventory }
}

function Get-DellWarmRows {
  param($Evidence, [switch]$RequireHits)
  $rows = @($Evidence.coverage | ForEach-Object { $_.rows } | Where-Object { $_['class'] -ceq 'B' })
  $ids = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
  foreach ($row in $rows) {
    if ($row['id'] -isnot [string] -or !$row.id -or !$ids.Add($row.id) -or
        $row['key'] -isnot [string] -or !$row.key -or $row['status'] -cne 'pass' -or
        $row['coverage'] -cnotin @('hit', 'ran') -or ($RequireHits -and $row.coverage -cne 'hit')) {
      throw "Missing, duplicate, unkeyed or nonpassing Class B reuse row. See $($Evidence.logPath)"
    }
  }
  return $rows
}

function Get-DellWarmOrigin {
  param($Context, $Evidence, [string]$Tree)
  # Installed 0.6.57 can reuse its original empty compile census at the door.
  # Recover only this exact production origin, never arbitrary prior coverage.
  $receiptPath = 'D:\scratch\gate-ready\receipts-dell-warm-c41f7373902a4c479f2094355f69db5f-first\gate.json'
  $coveragePath = 'D:\.rightkit-managed\runs\rightkit-gate-coverage\rustright-2026-11-18T21-16-53-149Z-53188.json'
  $receiptSha = 'e7fb0da1b2465e249cbc5945dcf34f19af8e0e256a3587c40d829f73d558f5d5'
  $coverageSha = '760b795c65cdd97663b304e34c1967c6498fedadf5fd9bfa0f96afb30e1a5dcf'
  if ($env:COMPUTERNAME -cne 'BOGUS-DELL' -or
      [IO.Path]::GetFullPath($Context.ManagedRoot).TrimEnd('\', '/') -ine 'D:\.rightkit-managed' -or
      [IO.Path]::GetFullPath($Context.FixtureRoot).TrimEnd('\', '/') -ine 'D:\Claude\rustright' -or
      $Context.FixtureCommit -cne 'e0e3dc1689244b7dfa21e2f740ca53135edc78de' -or
      $Tree -cne '4e11e6170357fcdda998ce3af256bcaf62eb6d94' -or
      $Evidence.log -notmatch '\[compile\] already passed for this exact input \(commit, tree, lockfiles, gate, toolchain\) and its outputs are intact') {
    throw 'Empty warm baseline has no eligible pinned Dell production origin'
  }
  if ((Get-FileHash -LiteralPath $receiptPath -Algorithm SHA256).Hash -ine $receiptSha -or
      (Get-FileHash -LiteralPath $coveragePath -Algorithm SHA256).Hash -ine $coverageSha) {
    throw 'Pinned Dell warm origin receipt or coverage changed'
  }
  $origin = Get-Content -LiteralPath $receiptPath -Raw | ConvertFrom-Json -AsHashtable -DateKind String
  $report = Get-Content -LiteralPath $coveragePath -Raw | ConvertFrom-Json -AsHashtable -DateKind String
  if ($origin.schema -cne 'rightkit.gate-receipt/1' -or $origin.commit -cne $Context.FixtureCommit -or
      $origin.app -cne $Evidence.receipt.app -or
      ($origin.binding | ConvertTo-Json -Compress -Depth 20) -cne ($Evidence.receipt.binding | ConvertTo-Json -Compress -Depth 20) -or
      ($origin.stages.compile | ConvertTo-Json -Compress -Depth 30) -cne ($Evidence.receipt.stages.compile | ConvertTo-Json -Compress -Depth 30) -or
      $origin.stages.compile.at -cne '2026-11-18T21:13:18.748Z' -or
      $origin.stages.compile.snapshot.path -cne 'D:\.rightkit-managed\snapshots\ccd56d1c8b34a766' -or
      $origin.stages.compile.snapshot.tree -cne $Tree -or $origin.stages.compile.snapshot.intactAfter -ne $true -or
      $report.schema -cne 'rightkit.gate-coverage/1' -or $report.commit -cne $Context.FixtureCommit -or
      $report.startedAt -cne '2026-11-18T21:13:44.530Z' -or $report.endedAt -cne '2026-11-18T21:16:53.147Z' -or
      [DateTimeOffset]::Parse($report.endedAt) -gt [DateTimeOffset]::Parse($Evidence.receipt.stages.check.at)) {
    throw 'Pinned Dell warm origin is not the identical dated compile stage and input binding'
  }
  $source = @{ coverage = @(@{ path = $coveragePath; rows = @($report.scans) }); logPath = $coveragePath }
  $rows = @(Get-DellWarmRows $source -RequireHits)
  if ($rows.Count -ne 83 -or $report.totals.planned -ne 111 -or $report.totals.hit -ne 83 -or
      $report.totals.ran -ne 0 -or $report.totals.skipped -ne 28 -or @($report.scans).Count -ne 111) {
    throw 'Pinned Dell warm origin has incomplete production coverage'
  }
  return @{ rows = $rows; receipt = $receiptPath; receiptSha256 = $receiptSha; coverage = $coveragePath;
    coverageSha256 = $coverageSha; compileAt = $origin.stages.compile.at; startedAt = $report.startedAt; endedAt = $report.endedAt }
}

function Get-DellWarmBrokerEvents {
  param([string]$Path, $Checkpoint, [string]$Snapshot, [string]$Fixture, [string]$EvidencePath, [array]$Discovery)
  $current = Get-Item -LiteralPath $Path
  if ($current.CreationTimeUtc -ne $Checkpoint.CreationTimeUtc -or $current.Length -lt $Checkpoint.Length) {
    throw "Broker event log rotated during warm repeat: $Path"
  }
  $stream = [IO.File]::Open($Path, 'Open', 'Read', ('ReadWrite, Delete'))
  try {
    if ($stream.Length -lt $Checkpoint.Length) { throw "Broker event log shrank during warm repeat: $Path" }
    $null = $stream.Seek($Checkpoint.Length, 'Begin')
    $reader = [IO.StreamReader]::new($stream)
    try {
      $events = @()
      $matched = @()
      $queued = @{}
      $observedVersions = @()
      while ($null -ne ($line = $reader.ReadLine())) {
        if (!$line.Trim()) { continue }
        $entry = $line | ConvertFrom-Json -AsHashtable -DateKind String
        if ($entry -isnot [Collections.IDictionary]) { throw "Malformed broker event: $Path" }
        $events += $line
        if ($entry['type'] -cin @('QUEUED', 'STARTED')) {
          if (!$entry['id']) { throw "Broker emitted an event without a request id: $Path" }
          if ($entry['type'] -ceq 'QUEUED') { $queued[$entry.id] = $entry }
          $admission = $queued[$entry.id]
          $version = $null -ne $admission -and $admission['command'] -cin @('rustc -V', 'cargo --version') -and
            $admission['lane'] -ceq 'CONTROL' -and $admission['requester'] -is [Collections.IDictionary] -and
            (($admission.command -ceq 'rustc -V' -and $admission.requester['shim'] -ceq 'rustc') -or
             ($admission.command -ceq 'cargo --version' -and $admission.requester['shim'] -ceq 'cargo'))
          if ($version) {
            $at = [DateTimeOffset]::Parse($admission.at)
            $linked = @($Discovery | Where-Object {
              $begin = [DateTimeOffset]::Parse($_.at)
              $sameCommand = ($_.args.Count -eq 2 -and ($_.args -join ' ') -ceq $admission.command) -or
                ($_.args.Count -eq 4 -and $_.args[3].EndsWith(('" ' + $admission.command + '"'), [StringComparison]::Ordinal))
              $sameCommand -and $at -ge $begin -and $at -le $begin.AddMilliseconds($_.ms)
            })
            $observedVersions += @{ event = $entry; gateSpawnLinked = $linked.Count -gt 0 }
            continue
          }
          $workspace = $entry['workspace']
          if (!$workspace -and $admission) { $workspace = $admission['workspace'] }
          if (!$workspace) { throw "Broker emitted an unattributable non-discovery $($entry.type) event: $Path" }
          if ((Test-DellWarmPathWithin $Snapshot $workspace) -or (Test-DellWarmPathWithin $Fixture $workspace)) {
            $matched += $entry
          }
        }
      }
      [IO.File]::WriteAllLines($EvidencePath, [string[]]$events)
      return @{ workload = $matched; versionDiscovery = $observedVersions }
    } finally { $reader.Dispose() }
  } finally { $stream.Dispose() }
}

function Invoke-DellProbeWarm {
  param([Parameter(Mandatory)]$Context)
  $tree = & git --no-optional-locks --no-replace-objects -C $Context.FixtureRoot rev-parse --verify "$($Context.FixtureCommit)^{tree}"
  if ($LASTEXITCODE -ne 0 -or $tree -cnotmatch '^[0-9a-f]{40}$') { throw 'Could not bind Dell warm repeat to the committed fixture tree' }

  $label = 'dell-warm-' + $Context.RunNonce
  $baseline = Get-DellWarmEvidence $Context "$label-first" $tree
  $snapshot = $baseline.receipt.stages.compile.snapshot['path']
  if (!$snapshot -or !(Test-DellWarmPathWithin (Join-Path $Context.ManagedRoot 'snapshots') $snapshot)) {
    throw "Baseline compile receipt names no managed snapshot: $($baseline.receiptPath)"
  }
  $eventPath = Join-Path $Context.ManagedRoot 'rightkit-build-control/logs/events.ndjson'
  $checkpoint = Get-Item -LiteralPath $eventPath
  $null = $checkpoint.Length
  $repeat = Get-DellWarmEvidence $Context "$label-repeat" $tree
  $eventEvidence = Join-Path $Context.RunRoot "$label-repeat.broker.jsonl"
  # This installed gate verifies tool identity before reusing its compile stage.
  # Recognize only its exact observed command shape. Shell payloads with extra
  # arguments or commands remain compile-work candidates below.
  $clientShim = Join-Path $Context.ManagedRoot 'agent-bin/rustright.cmd'
  $discovery = @($repeat.ledger | Where-Object {
    $tool = [IO.Path]::GetFileNameWithoutExtension($_.cmd)
    $direct = $_.cmd -ceq $Context.ClientPath -and $_.args.Count -eq 2 -and
      (($_.args[0] -ceq 'rustc' -and $_.args[1] -ceq '-V') -or
       ($_.args[0] -ceq 'cargo' -and $_.args[1] -ceq '--version'))
    $shell = $tool -eq 'cmd' -and $_.args.Count -eq 4 -and $_.args[0] -ceq '/d' -and
      $_.args[1] -ceq '/s' -and $_.args[2] -ceq '/c' -and
      ($_.args[3] -ceq ('""' + $clientShim + '" rustc -V"') -or
       $_.args[3] -ceq ('""' + $clientShim + '" cargo --version"'))
    ($direct -or $shell) -and $_['status'] -eq 0 -and $_['at'] -and $_['ms'] -is [ValueType]
  })
  $brokerEvents = Get-DellWarmBrokerEvents $eventPath $checkpoint $snapshot $Context.FixtureRoot $eventEvidence $discovery
  if ($brokerEvents.workload.Count) { throw "Warm repeat queued or started $($brokerEvents.workload.Count) fixture compile event(s). See $eventEvidence" }

  # Class A may perform read-only Cargo metadata and host discovery. The probe counts
  # compile work, including calls relayed through the Windows command shim.
  $compileTools = @($repeat.ledger | Where-Object {
    if ($discovery -contains $_) { return $false }
    $tool = [IO.Path]::GetFileNameWithoutExtension($_.cmd)
    $argsText = $_.args -join ' '
    ($tool -match '^(rustc|clippy-driver|cargo-clippy|rustdoc)$' -and $argsText -notmatch '^(?:--version|-vV|-Vv|-V|--verbose)(?:\s+(?:--version|-vV|-Vv|-V|--verbose))*$') -or
      ($tool -eq 'cargo' -and $argsText -match '(?:^|\s)(?:build|check|clippy|doc|test|bench|rustc|rustdoc|run)(?:\s|$)') -or
      $tool -match '^rustright(?:-client)?$' -or
      ($tool -in @('cmd', 'powershell', 'pwsh', 'node') -and
        $argsText -match '(?i)\b(?:rustright|rustright-client|rustc|clippy-driver|cargo-clippy)(?:\.exe|\.cmd)(?=[\s"'';|&]|$)')
  })
  if ($compileTools.Count) { throw "Warm repeat started $($compileTools.Count) compiler or broker client process(es). See $($repeat.ledgerPath)" }
  $planning = @($repeat.ledger | Where-Object {
    [IO.Path]::GetFileNameWithoutExtension($_.cmd) -ceq 'cargo' -and
      ($_.args -join ' ') -cnotmatch '^(?:--version|-V)$'
  })

  $original = $baseline.receipt.stages.compile
  $reused = $repeat.receipt.stages.compile
  if (($baseline.receipt.binding | ConvertTo-Json -Compress -Depth 20) -cne ($repeat.receipt.binding | ConvertTo-Json -Compress -Depth 20) -or
      $original.snapshot.path -cne $reused.snapshot.path) {
    throw "Warm repeat changed its snapshot or exact input binding. See $($repeat.receiptPath)"
  }
  $baselineRows = @(Get-DellWarmRows $baseline -RequireHits:$baseline.emptyInventory)
  $baselineOrigin = $null
  if ($baseline.emptyInventory -and !$baselineRows.Count) {
    $baselineOrigin = Get-DellWarmOrigin $Context $baseline $tree
    $baselineRows = @($baselineOrigin.rows)
  }
  # All-hit rows have no fresh broker outputDir, so the installed producer emits
  # an empty census. That proves row reuse, never actual output-file integrity.
  if ($baseline.emptyInventory -and !$baselineRows.Count) {
    throw "Empty baseline output census has no complete passing Class B row-hit evidence. See $($baseline.logPath)"
  }
  $rows = @(Get-DellWarmRows $repeat -RequireHits)
  $stageHit = $repeat.log -match '\[compile\] already passed for this exact input \(commit, tree, lockfiles, gate, toolchain\) and its outputs are intact'
  if ($stageHit) {
    if (($original | ConvertTo-Json -Compress -Depth 30) -cne ($reused | ConvertTo-Json -Compress -Depth 30)) {
      throw "Warm stage reuse changed its compile receipt. See $($repeat.receiptPath)"
    }
  } else {
    if (!$baselineRows.Count -or $rows.Count -ne $baselineRows.Count) {
      throw "Warm row reuse has missing Class B coverage. See $($repeat.logPath)"
    }
    $byId = @{}
    foreach ($row in $baselineRows) { $byId[$row.id] = $row }
    foreach ($row in $rows) {
      $prior = $byId[$row.id]
      if (!$prior -or $row.key -cne $prior.key -or $row['group'] -cne $prior['group']) {
        throw "Warm row reuse changed a Class B row id, key or group. See $($repeat.logPath)"
      }
    }
  }
  if ($repeat.coverage.Count -gt 0 -and !$rows.Count) {
    throw "Warm repeat emitted coverage without Class B rows. See $($repeat.logPath)"
  }
  $reuse = if ($stageHit) { 'stage' } else { 'rows' }

  return [ordered]@{
    name = 'warm-repeat'; status = 'PASS'; layer = "installed gate Class B $reuse reuse"; commit = $Context.FixtureCommit; tree = $tree
    classB = @{ reuse = $reuse; hitRows = @($rows | ForEach-Object { $_.id }); baselineRows = $baselineRows.Count; coverage = @($repeat.coverage | ForEach-Object { $_.path }); baselineCoverage = @($baseline.coverage | ForEach-Object { $_.path }); outputInventorySha256 = $reused.outputs.digest; outputInventoryEntries = $reused.outputs.entries; outputIntegrityProven = !$repeat.emptyInventory }
    brokerCompileRequests = 0; compileToolStarts = 0; versionDiscoveryToolStarts = $discovery.Count
    versionDiscoverySpawns = $discovery; cargoPlanningToolStarts = $planning.Count
    baselineProductionOrigin = $baselineOrigin
    brokerVersionRequestsObserved = @($brokerEvents.versionDiscovery | Where-Object { $_.event['type'] -ceq 'QUEUED' }).Count
    brokerRequestsLinkedToGate = @($brokerEvents.versionDiscovery | Where-Object { $_.event['type'] -ceq 'QUEUED' -and $_.gateSpawnLinked }).Count
    brokerVersionDiscovery = $brokerEvents.versionDiscovery; brokerEvents = $eventEvidence
    baseline = @{ gateLog = $baseline.logPath; batchLog = $baseline.batchLog; receipt = $baseline.receiptPath; spawnLedger = $baseline.ledgerPath }
    repeat = @{ gateLog = $repeat.logPath; batchLog = $repeat.batchLog; receipt = $repeat.receiptPath; spawnLedger = $repeat.ledgerPath }
  }
}
