# =====================================================================
# Regression Test Suite: -StopWatcher also stops running upload processes
# Builds a throwaway installation with a fake watcher, its child "upload",
# an orphaned gotohp-cli upload and an unrelated process, then runs the
# real -StopWatcher from that installation.
# =====================================================================
$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$watchScript = Join-Path $repoRoot "WatchAndUpload.ps1"

$passed = 0
$failed = 0
function Assert-Condition([string]$name, [bool]$condition, [string]$detail = "") {
    if ($condition) { Write-Host "  [PASS] $name" -ForegroundColor Green; $script:passed++ }
    else { Write-Host "  [FAIL] ${name}: $detail" -ForegroundColor Red; $script:failed++ }
}

# -StopWatcher stops every WatchAndUpload.ps1 on the machine: never run while a real one is active
$real = @(Get-CimInstance Win32_Process | Where-Object {
    $_.ProcessId -ne $PID -and ($_.Name -eq "powershell.exe" -or $_.Name -eq "pwsh.exe") -and
    $_.CommandLine -match '(?i)-File\s+"?[^"]*WatchAndUpload\.ps1'
})
if ($real.Count -gt 0) {
    Write-Host "  [SKIP] A real watcher is running (PID $($real[0].ProcessId)); not testing -StopWatcher" -ForegroundColor Gray
    exit 0
}

$install = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_stop_test_" + [guid]::NewGuid().ToString("N"))
[System.IO.Directory]::CreateDirectory($install) | Out-Null
$psExe = (Get-Process -Id $PID).Path
$winPs = Join-Path $env:SystemRoot "System32\WindowsPowerShell\v1.0\powershell.exe"
$started = New-Object 'System.Collections.Generic.List[int]'
try {
    Copy-Item -LiteralPath $watchScript -Destination (Join-Path $install "WatchAndUpload.ps1")

    # Fake watcher: a script named WatchAndUpload.ps1 that starts a child "upload" and waits
    $fakeDir = Join-Path $install "fake"
    [System.IO.Directory]::CreateDirectory($fakeDir) | Out-Null
    $childPidFile = Join-Path $install "child.pid"
    [System.IO.File]::WriteAllText((Join-Path $fakeDir "WatchAndUpload.ps1"), @"
`$c = Start-Process -FilePath '$winPs' -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 120' -WindowStyle Hidden -PassThru
[System.IO.File]::WriteAllText('$childPidFile', [string]`$c.Id)
Start-Sleep -Seconds 120
"@)
    $watcher = Start-Process -FilePath $psExe -ArgumentList @("-NoProfile", "-File", (Join-Path $fakeDir "WatchAndUpload.ps1")) -WindowStyle Hidden -PassThru
    $started.Add($watcher.Id)

    # Orphaned upload from an earlier crash: this installation's gotohp-cli binary running "upload"
    $fakeCli = Join-Path $install "gotohp-cli-test.exe"
    Copy-Item -LiteralPath $winPs -Destination $fakeCli
    $orphan = Start-Process -FilePath $fakeCli -ArgumentList @("-NoProfile", "-Command", "Start-Sleep -Seconds 120 #", "upload") -WindowStyle Hidden -PassThru
    $started.Add($orphan.Id)

    # Unrelated process that must survive
    $bystander = Start-Process -FilePath $winPs -ArgumentList @("-NoProfile", "-Command", "Start-Sleep -Seconds 120") -WindowStyle Hidden -PassThru
    $started.Add($bystander.Id)

    # A process that only mentions the script name (like an editor or a shell command), with a child:
    # neither may be stopped
    $mentionChildFile = Join-Path $install "mention_child.pid"
    $mentioner = Start-Process -FilePath $winPs -ArgumentList @("-NoProfile", "-Command",
        "`$c = Start-Process -FilePath '$winPs' -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 120' -WindowStyle Hidden -PassThru; [IO.File]::WriteAllText('$mentionChildFile', [string]`$c.Id); Start-Sleep -Seconds 120 # notes about WatchAndUpload.ps1") -WindowStyle Hidden -PassThru
    $started.Add($mentioner.Id)

    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    while (-not [System.IO.File]::Exists($childPidFile) -and [DateTime]::UtcNow -lt $deadline) { Start-Sleep -Milliseconds 200 }
    $childId = [int]([System.IO.File]::ReadAllText($childPidFile))
    $started.Add($childId)
    while (-not [System.IO.File]::Exists($mentionChildFile) -and [DateTime]::UtcNow -lt $deadline) { Start-Sleep -Milliseconds 200 }
    $mentionChildId = [int]([System.IO.File]::ReadAllText($mentionChildFile))
    $started.Add($mentionChildId)
    Assert-Condition "Fake watcher started its child upload" ($null -ne (Get-Process -Id $childId -ErrorAction SilentlyContinue))

    $out = & $psExe -NoProfile -File (Join-Path $install "WatchAndUpload.ps1") -StopWatcher 2>&1 | Out-String
    Start-Sleep -Milliseconds 800

    Assert-Condition "Watcher was stopped" ($null -eq (Get-Process -Id $watcher.Id -ErrorAction SilentlyContinue)) $out
    Assert-Condition "Watcher's running upload was stopped" ($null -eq (Get-Process -Id $childId -ErrorAction SilentlyContinue)) $out
    Assert-Condition "Orphaned gotohp-cli upload of this installation was stopped" ($null -eq (Get-Process -Id $orphan.Id -ErrorAction SilentlyContinue)) $out
    Assert-Condition "Unrelated process was left running" ($null -ne (Get-Process -Id $bystander.Id -ErrorAction SilentlyContinue))
    Assert-Condition "Process that only mentions WatchAndUpload.ps1 was left running" ($null -ne (Get-Process -Id $mentioner.Id -ErrorAction SilentlyContinue))
    Assert-Condition "...and so was its child" ($null -ne (Get-Process -Id $mentionChildId -ErrorAction SilentlyContinue))
    Assert-Condition "Output reports stopped upload processes" ($out -match "running upload process\(es\) were stopped") $out
} finally {
    foreach ($id in $started) { Stop-Process -Id $id -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Milliseconds 300
    Remove-Item -LiteralPath $install -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host "`n  Passed: $passed  Failed: $failed" -ForegroundColor $(if ($failed -eq 0) { "Green" } else { "Red" })
if ($failed -gt 0) { exit 1 } else { exit 0 }
