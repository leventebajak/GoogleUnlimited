# =====================================================================
# Regression Test Suite: Parallel upload pool, batching, readiness,
# permanent failures and JFIF-as-JPG upload.
# Drives the real pool functions against a fake gotohp (a PowerShell script),
# so nothing is sent to Google Photos.
# =====================================================================
$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$watchScript = Join-Path $repoRoot "WatchAndUpload.ps1"

$tokens = $null
$parseErrors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile($watchScript, [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count -gt 0) { throw "WatchAndUpload.ps1 contains parse errors: $($parseErrors -join '; ')" }

$fnNames = @("Request-Upload", "Get-FileReadiness", "New-UploadEntry", "Remove-UploadEntry", "Start-UploadJob",
             "Get-UploadProgressLine", "Show-UploadProgress", "Get-UploadResults", "Complete-UploadJob",
             "Initialize-ProcessIoCounters", "Update-JobProgress", "Format-Bytes", "Get-BacklogLine",
             "Test-PanelSupported", "Clear-UploadPanel", "Clear-ProgressOutput",
             "Update-UploadPool", "Wait-UploadPool", "Format-WindowsArgument", "Format-RemainingTime",
             "Safe-ConsoleWrite", "Test-IsSymlinkOrJunction", "Get-FileHashSafe")
foreach ($functionName in $fnNames) {
    $functionAst = $ast.Find({
        param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $functionName
    }, $true)
    if (-not $functionAst) { throw "Could not find function $functionName" }
    Invoke-Expression $functionAst.Extent.Text
}

$passed = 0
$failed = 0
function Assert-Condition([string]$name, [bool]$condition, [string]$detail = "") {
    if ($condition) { Write-Host "  [PASS] $name" -ForegroundColor Green; $script:passed++ }
    else { Write-Host "  [FAIL] ${name}: $detail" -ForegroundColor Red; $script:failed++ }
}

# Stubs for database / logging side effects
$script:saved = New-Object 'System.Collections.Generic.List[object]'
$script:permFailed = New-Object 'System.Collections.Generic.Dictionary[string,string]'
$script:logs = New-Object 'System.Collections.Generic.List[string]'
function Write-Log([string]$msg, [string]$level = "INFO") { $script:logs.Add("$level|$msg") }
function Test-IsDuplicateUpload([string]$p) { return $false }
function Test-IsPermanentlyFailed([string]$p) { return $script:permFailed.ContainsKey($p) }
function Save-PermanentFailure([string]$path, [long]$size, [long]$ticks, [string]$reason) { $script:permFailed[$path] = $reason }
function Save-Upload { param($path, $mediaKey, $fileName, $fileSize, $contentHash, $lastWriteTicks)
    $script:saved.Add([pscustomobject]@{ Path = $path; Key = $mediaKey; Ticks = $lastWriteTicks }); return $true }
function Save-Retry([string]$path, [int]$attempts) { $script:retryMap[$path] = $attempts }
function Remove-Retry([string]$path) { $null = $script:retryMap.Remove($path) }
function Remove-UploadedSourceFile { }
function Protect-FileAcl([string]$p) { }
function Write-WatcherState([switch]$Force) { }   # covered by test_end_to_end.ps1

function Reset-PoolState {
    $script:saved.Clear(); $script:permFailed.Clear(); $script:logs.Clear()
    $script:history     = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:inFlight    = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:queuedPaths = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:retryMap    = New-Object 'System.Collections.Generic.Dictionary[string,int]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:readyState  = New-Object 'System.Collections.Generic.Dictionary[string,long]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:uploadQueue   = New-Object 'System.Collections.Generic.Queue[object]'
    $script:activeUploads = New-Object 'System.Collections.Generic.List[object]'
    $script:uploadStats = [pscustomobject]@{ QueuedFiles = 0; QueuedBytes = 0.0; DoneFiles = 0; DoneBytes = 0.0; Uploaded = 0; UploadedBytes = 0.0; AlreadyInLibrary = 0; Failed = 0 }
    $script:panelLines = 0
    if ([System.IO.File]::Exists($callLog)) { [System.IO.File]::Delete($callLog) }
}

function Invoke-Pool([int]$timeoutSec = 60) {
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $maxActive = 0
    while ((Update-UploadPool) -gt 0 -and $sw.Elapsed.TotalSeconds -lt $timeoutSec) {
        $maxActive = [Math]::Max($maxActive, $script:activeUploads.Count)
        Start-Sleep -Milliseconds 100
    }
    Write-Host ""
    return [pscustomobject]@{ MaxActive = $maxActive; Seconds = $sw.Elapsed.TotalSeconds }
}

function New-TestFile([string]$name, [int]$ageMinutes = 5) {
    $f = Join-Path $tempRoot $name
    [System.IO.File]::WriteAllBytes($f, (New-Object byte[] 20480))
    [System.IO.File]::SetLastWriteTimeUtc($f, [DateTime]::UtcNow.AddMinutes(-$ageMinutes))
    return $f
}

function Get-Calls {
    if (-not [System.IO.File]::Exists($callLog)) { return @() }
    return @([System.IO.File]::ReadAllLines($callLog) | Where-Object { $_ } | ForEach-Object {
        $p = $_.Split('|'); [pscustomobject]@{ S = [long]$p[0]; E = [long]$p[1]; Count = [int]$p[2]; Paths = $p[3].Split(';'); Exist = $p[4] -eq 'True' } })
}

$tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_upload_test_" + [guid]::NewGuid().ToString("N"))
[System.IO.Directory]::CreateDirectory($tempRoot) | Out-Null
try {
    $callLog = Join-Path $tempRoot "calls.log"
    $fake = Join-Path $tempRoot "fake_gotohp.ps1"
    # Fake gotohp: takes every existing file argument, sleeps, and prints the --no-tui JSON summary.
    # Names containing "skipme" are refused with a skipCode; "failme" fail with an error.
    [System.IO.File]::WriteAllText($fake, @'
$paths = @($args | Where-Object { Test-Path -LiteralPath $_ -PathType Leaf })
$start = [DateTime]::UtcNow.Ticks
# Like gotohp: read each file once to hash it; files not yet in the library are read again while "sending"
foreach ($p in $paths) { $null = [System.IO.File]::ReadAllBytes($p) }
Start-Sleep -Milliseconds 600
foreach ($p in $paths) {
    if ($p -like "*inlib*") { continue }
    $fs = [System.IO.File]::OpenRead($p)
    $buf = New-Object byte[] 1048576
    while ($fs.Read($buf, 0, $buf.Length) -gt 0) { if ($fs.Length -gt 2MB) { Start-Sleep -Milliseconds 80 } }
    $fs.Dispose()
}
Start-Sleep -Milliseconds 600
$allExist = -not ($paths | Where-Object { -not (Test-Path -LiteralPath $_) })
$line = "$start|$([DateTime]::UtcNow.Ticks)|$($paths.Count)|$($paths -join ';')|$allExist"
for ($i = 0; $i -lt 50; $i++) { try { [System.IO.File]::AppendAllText($env:GU_CALL_LOG, $line + [Environment]::NewLine); break } catch { Start-Sleep -Milliseconds 20 } }
$results = foreach ($p in $paths) {
    if ($p -like "*skipme*") { [ordered]@{ path = $p; paths = @($p); success = $false; skipCode = "UNSUPPORTED"; skipReason = "unsupported file" } }
    elseif ($p -like "*failme*") { [ordered]@{ path = $p; paths = @($p); success = $false; error = "boom" } }
    else { [ordered]@{ path = $p; paths = @($p); success = $true; mediaKey = "key-" + [IO.Path]::GetFileName($p) } }
}
[ordered]@{ total = $paths.Count; results = @($results) } | ConvertTo-Json -Depth 5
'@)
    $env:GU_CALL_LOG = $callLog

    $script:GOTOHP = (Get-Process -Id $PID).Path
    $script:CONFIG_ARGS = @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $fake)
    $portableConfig = Join-Path $tempRoot "none.config"
    $ForceResync = $false; $Account = ""; $Album = ""
    $script:DELETE_FROM_HOST = $false
    $script:MAX_RETRY = 3
    $script:lastUploadSpeed = 2MB
    $script:UPLOAD_SLOTS = 3
    $script:BAR_WIDTH = 14
    $script:BATCH_MAX = 20
    $script:BATCH_FILE_MAX_BYTES = 50MB
    $script:READY_TIMEOUT_SECS = 90
    $script:lastProgressRender = [DateTime]::MinValue
    $script:panelLines = 0
    $script:panelSupported = $false   # tests capture output: use the single-line fallback
    $script:ioCountersAvailable = $null
    $script:EXT = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    foreach ($e in @(".jpg", ".jfif")) { $null = $script:EXT.Add($e) }
    $script:JPEG_ALIAS_EXT = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $null = $script:JPEG_ALIAS_EXT.Add(".jfif")

    # -----------------------------------------------------------------
    Write-Host "`nTest Set 1: Parallel upload pool (few files, one per process)" -ForegroundColor Yellow
    Reset-PoolState
    $files = @(1..5 | ForEach-Object { New-TestFile "photo$_.jpg" })
    $jfif = New-TestFile "scan.jfif"
    $files += $jfif
    foreach ($f in $files) { Request-Upload $f -PreChecked }
    Request-Upload $files[0] -PreChecked   # duplicate request is ignored
    Assert-Condition "Duplicate request is not queued twice" ($script:uploadQueue.Count -eq 6) "Queue=$($script:uploadQueue.Count)"
    $run = Invoke-Pool
    $calls = Get-Calls
    Assert-Condition "All 6 files were uploaded" ($script:saved.Count -eq 6) "saved=$($script:saved.Count)"
    Assert-Condition "Pool never exceeds 3 concurrent processes" ($run.MaxActive -le 3) "max=$($run.MaxActive)"
    Assert-Condition "Pool runs uploads concurrently" ($run.MaxActive -ge 2) "max=$($run.MaxActive)"
    $overlap = $false
    foreach ($a in $calls) { foreach ($b in $calls) { if ($a -ne $b -and $a.S -lt $b.E -and $b.S -lt $a.E) { $overlap = $true } } }
    Assert-Condition "Fake gotohp processes overlapped in time" $overlap
    Assert-Condition "Successful uploads record last-write ticks" (@($script:saved | Where-Object { $_.Ticks -gt 0 }).Count -eq 6)
    Assert-Condition "Media keys come from per-file results" (@($script:saved | Where-Object { $_.Key -like "key-*" }).Count -eq 6)
    Assert-Condition "In-flight set is empty after completion" ($script:inFlight.Count -eq 0)
    Write-Host "    (6 x 1.2s uploads finished in $([Math]::Round($run.Seconds,1))s with 3 slots)" -ForegroundColor DarkGray

    Write-Host "`nTest Set 2: JFIF uploaded as .jpg copy" -ForegroundColor Yellow
    $jfifCall = $calls | Where-Object { $_.Paths -like "*scan.jpg" } | Select-Object -First 1
    Assert-Condition "JFIF file was sent to gotohp with a .jpg extension" ([bool]$jfifCall)
    Assert-Condition "The .jpg copy existed while uploading" ($jfifCall -and $jfifCall.Exist)
    $tempCopy = @($jfifCall.Paths | Where-Object { $_ -like "*scan.jpg" })[0]
    Assert-Condition "Temporary .jpg copy is removed afterwards" (-not [System.IO.File]::Exists($tempCopy)) $tempCopy
    Assert-Condition "Upload is recorded under the original .jfif path" (@($script:saved | Where-Object { $_.Path -eq $jfif }).Count -eq 1)
    Assert-Condition "Original .jfif file is untouched" ([System.IO.File]::Exists($jfif))

    # -----------------------------------------------------------------
    Write-Host "`nTest Set 3: Backlog is batched into fewer gotohp processes" -ForegroundColor Yellow
    Reset-PoolState
    $backlog = @(1..30 | ForEach-Object { New-TestFile "backlog$_.jpg" })
    foreach ($f in $backlog) { Request-Upload $f -PreChecked }
    $run = Invoke-Pool
    $calls = Get-Calls
    Assert-Condition "All 30 backlog files were uploaded" ($script:saved.Count -eq 30) "saved=$($script:saved.Count)"
    Assert-Condition "Backlog used well under 30 processes" ($calls.Count -le 12) "processes=$($calls.Count)"
    Assert-Condition "Every file was sent exactly once" (@($calls | ForEach-Object { $_.Paths }).Count -eq 30)
    Assert-Condition "Batches never exceed BATCH_MAX files" (-not ($calls | Where-Object { $_.Count -gt $script:BATCH_MAX }))
    Write-Host "    (30 files in $($calls.Count) processes, $([Math]::Round($run.Seconds,1))s)" -ForegroundColor DarkGray

    # -----------------------------------------------------------------
    Write-Host "`nTest Set 4: Refused and failing files" -ForegroundColor Yellow
    Reset-PoolState
    $skip = New-TestFile "skipme.jpg"
    $fail = New-TestFile "failme.jpg"
    $good = New-TestFile "good.jpg"
    foreach ($f in @($skip, $fail, $good)) { Request-Upload $f -PreChecked }
    $null = Invoke-Pool
    Assert-Condition "Good file in the same run is uploaded" (@($script:saved | Where-Object { $_.Path -eq $good }).Count -eq 1)
    Assert-Condition "File refused by gotohp is marked permanently failed at once" ($script:permFailed.ContainsKey($skip))
    Assert-Condition "Refused file is not put in the retry queue" (-not $script:retryMap.ContainsKey($skip))
    Assert-Condition "Failing file is queued for retry (attempt 1)" ($script:retryMap[$fail] -eq 1) "retry=$($script:retryMap[$fail])"
    foreach ($n in 2..3) {
        Request-Upload $fail
        $null = Invoke-Pool
    }
    Assert-Condition "After 3 failures the file is marked permanently failed" ($script:permFailed.ContainsKey($fail))
    Assert-Condition "...and removed from the retry queue" (-not $script:retryMap.ContainsKey($fail))
    $before = (Get-Calls).Count
    Request-Upload $fail
    $null = Invoke-Pool
    Assert-Condition "A permanently failed, unchanged file is not uploaded again" ((Get-Calls).Count -eq $before)

    # -----------------------------------------------------------------
    Write-Host "`nTest Set 5: A file still being written does not block others" -ForegroundColor Yellow
    Reset-PoolState
    $busy = Join-Path $tempRoot "recording.jpg"
    $writer = [System.IO.File]::Open($busy, [System.IO.FileMode]::Create, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
    $writer.Write((New-Object byte[] 20480), 0, 20480); $writer.Flush()
    $other = New-TestFile "ready.jpg"
    Request-Upload $busy
    Request-Upload $other
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    while ($sw.Elapsed.TotalSeconds -lt 6) { $null = Update-UploadPool; Start-Sleep -Milliseconds 100 }
    Assert-Condition "Ready file uploaded while the other file was still locked" (@($script:saved | Where-Object { $_.Path -eq $other }).Count -eq 1)
    Assert-Condition "Locked file is still waiting in the queue" ($script:queuedPaths.Contains($busy) -and -not ($script:saved | Where-Object { $_.Path -eq $busy }))
    $writer.Dispose()
    [System.IO.File]::SetLastWriteTimeUtc($busy, [DateTime]::UtcNow.AddMinutes(-1))
    $null = Invoke-Pool
    Assert-Condition "Locked file uploads once the writer closes it" (@($script:saved | Where-Object { $_.Path -eq $busy }).Count -eq 1)

    # -----------------------------------------------------------------
    Write-Host "`nTest Set 6: Real progress from disk-read counters" -ForegroundColor Yellow
    Reset-PoolState
    $big = Join-Path $tempRoot "bigphoto.jpg"
    $rnd = New-Object byte[] (16MB); (New-Object System.Random 7).NextBytes($rnd)
    [System.IO.File]::WriteAllBytes($big, $rnd)
    [System.IO.File]::SetLastWriteTimeUtc($big, [DateTime]::UtcNow.AddMinutes(-5))
    $known = Join-Path $tempRoot "inlib_photo.jpg"
    [System.IO.File]::WriteAllBytes($known, $rnd[0..(8MB - 1)])
    [System.IO.File]::SetLastWriteTimeUtc($known, [DateTime]::UtcNow.AddMinutes(-5))
    Request-Upload $big -PreChecked
    Request-Upload $known -PreChecked
    $phases = New-Object 'System.Collections.Generic.HashSet[string]'
    $midUpload = $false
    $backlogLine = ""
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    while ((Update-UploadPool) -gt 0 -and $sw.Elapsed.TotalSeconds -lt 60) {
        foreach ($j in $script:activeUploads) {
            Update-JobProgress $j
            if ($j.Real) { $null = $phases.Add($j.Phase) }
            if ($j.Real -and $j.Phase -eq "uploading" -and $j.SentBytes -gt 1MB -and $j.SentBytes -lt ($j.FileBytes - 1MB)) { $midUpload = $true }
        }
        if (-not $backlogLine -and $script:activeUploads.Count -gt 0) { $backlogLine = Get-BacklogLine }
        Start-Sleep -Milliseconds 50
    }
    Write-Host ""
    Assert-Condition "Disk-read counters are available" ($script:ioCountersAvailable -eq $true)
    Assert-Condition "Progress went through checking and uploading phases" ($phases.Contains("checking") -and $phases.Contains("uploading")) ($phases -join ",")
    Assert-Condition "Progress showed real partial bytes mid-upload" $midUpload
    Assert-Condition "File read only once is reported as already in the library" ($script:uploadStats.AlreadyInLibrary -eq 1) "already=$($script:uploadStats.AlreadyInLibrary)"
    Assert-Condition "File read twice is reported as uploaded" ($script:uploadStats.Uploaded -eq 1 -and $script:uploadStats.UploadedBytes -eq 16MB) "uploaded=$($script:uploadStats.Uploaded)"
    Assert-Condition "Backlog line shows file and byte totals" ($backlogLine -match "of 2 files" -and $backlogLine -match "24[.,]0 MB") $backlogLine
    Assert-Condition "Both files recorded as uploaded in the database" ($script:saved.Count -eq 2)
    $line = Get-UploadProgressLine ([pscustomobject]@{ Name = "x.jpg"; FileBytes = 10MB; SentBytes = 5MB; Speed = 1MB; Phase = "uploading" })
    Assert-Condition "Progress line shows percent, bytes, speed and time left" ($line -match "50%" -and $line -match "5[.,]0 MB / 10[.,]0 MB" -and $line -match "1[.,]0 MB/s" -and $line -match "left") $line
} finally {
    Remove-Item Env:GU_CALL_LOG -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host "`n  Passed: $passed  Failed: $failed" -ForegroundColor $(if ($failed -eq 0) { "Green" } else { "Red" })
if ($failed -gt 0) { exit 1 } else { exit 0 }
