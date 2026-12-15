# =====================================================================
# Regression Test Suite: Parallel upload pool + JFIF-as-JPG upload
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

$fnNames = @("Request-Upload", "Start-UploadJob", "Get-UploadProgressLine", "Show-UploadProgress", "Complete-UploadJob",
             "Update-UploadPool", "Wait-UploadPool", "Wait-ForFileReady", "Format-WindowsArgument", "Format-RemainingTime",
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
function Write-Log([string]$msg, [string]$level = "INFO") {}
function Test-IsDuplicateUpload([string]$p) { return $false }
function Save-Upload { param($path, $mediaKey, $fileName, $fileSize, $contentHash, $lastWriteTicks)
    $script:saved.Add([pscustomobject]@{ Path = $path; Key = $mediaKey; Ticks = $lastWriteTicks }); return $true }
function Save-Retry([string]$path, [int]$attempts) { $script:retryMap[$path] = $attempts }
function Remove-Retry([string]$path) { $null = $script:retryMap.Remove($path) }
function Remove-UploadedSourceFile { }
function Protect-FileAcl([string]$p) { }

$tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_upload_test_" + [guid]::NewGuid().ToString("N"))
[System.IO.Directory]::CreateDirectory($tempRoot) | Out-Null
try {
    $callLog = Join-Path $tempRoot "calls.log"
    $fake = Join-Path $tempRoot "fake_gotohp.ps1"
    # Records start/end time and the received path, sleeps, then reports success like gotohp --no-tui
    [System.IO.File]::WriteAllText($fake, @"
`$p = `$args[`$args.Count - 1]
`$start = [DateTime]::UtcNow.Ticks
Start-Sleep -Milliseconds 1500
`$line = "`$start|`$([DateTime]::UtcNow.Ticks)|`$p|`$([System.IO.File]::Exists(`$p))"
for (`$i = 0; `$i -lt 50; `$i++) { try { [System.IO.File]::AppendAllText('$callLog', `$line + [Environment]::NewLine); break } catch { Start-Sleep -Milliseconds 20 } }
Write-Output '{"success": true, "mediaKey": "fake-key"}'
"@)

    $psExe = (Get-Process -Id $PID).Path
    $script:GOTOHP = $psExe
    $script:CONFIG_ARGS = @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $fake)
    $portableConfig = Join-Path $tempRoot "none.config"
    $ForceResync = $false; $Account = ""; $Album = ""
    $script:DELETE_FROM_HOST = $false
    $script:MAX_RETRY = 3
    $script:lastUploadSpeed = 2MB
    $script:UPLOAD_SLOTS = 3
    $script:BAR_WIDTH = 14
    $script:lastProgressRender = [DateTime]::MinValue
    $script:EXT = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    foreach ($e in @(".jpg", ".jfif")) { $null = $script:EXT.Add($e) }
    $script:JPEG_ALIAS_EXT = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $null = $script:JPEG_ALIAS_EXT.Add(".jfif")
    $script:history     = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:inFlight    = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:queuedPaths = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:retryMap    = New-Object 'System.Collections.Generic.Dictionary[string,int]' ([System.StringComparer]::OrdinalIgnoreCase)
    $script:uploadQueue   = New-Object 'System.Collections.Generic.Queue[object]'
    $script:activeUploads = New-Object 'System.Collections.Generic.List[object]'

    $files = @()
    for ($i = 1; $i -le 5; $i++) {
        $f = Join-Path $tempRoot "photo$i.jpg"
        [System.IO.File]::WriteAllBytes($f, (New-Object byte[] 20480))
        [System.IO.File]::SetLastWriteTimeUtc($f, [DateTime]::UtcNow.AddMinutes(-5))
        $files += $f
    }
    $jfif = Join-Path $tempRoot "scan.jfif"
    [System.IO.File]::WriteAllBytes($jfif, (New-Object byte[] 20480))
    [System.IO.File]::SetLastWriteTimeUtc($jfif, [DateTime]::UtcNow.AddMinutes(-5))
    $files += $jfif

    Write-Host "`nTest Set 1: Parallel upload pool" -ForegroundColor Yellow
    foreach ($f in $files) { Request-Upload $f -PreChecked }
    Request-Upload $files[0] -PreChecked   # duplicate request is ignored
    Assert-Condition "Duplicate request is not queued twice" ($script:uploadQueue.Count -eq 6) "Queue=$($script:uploadQueue.Count)"

    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $maxActive = 0
    while ((Update-UploadPool) -gt 0) {
        $maxActive = [Math]::Max($maxActive, $script:activeUploads.Count)
        Start-Sleep -Milliseconds 100
    }
    $elapsed = $sw.Elapsed.TotalSeconds
    Write-Host ""

    $calls = @([System.IO.File]::ReadAllLines($callLog) | Where-Object { $_ })
    Assert-Condition "All 6 files were uploaded" ($calls.Count -eq 6 -and $script:saved.Count -eq 6) "calls=$($calls.Count) saved=$($script:saved.Count)"
    Assert-Condition "Pool never exceeds 3 concurrent uploads" ($maxActive -le 3) "max=$maxActive"
    Assert-Condition "Pool actually runs uploads concurrently" ($maxActive -ge 2) "max=$maxActive"

    $spans = $calls | ForEach-Object { $p = $_.Split('|'); [pscustomobject]@{ S = [long]$p[0]; E = [long]$p[1] } }
    $overlap = $false
    foreach ($a in $spans) { foreach ($b in $spans) { if ($a -ne $b -and $a.S -lt $b.E -and $b.S -lt $a.E) { $overlap = $true } } }
    Assert-Condition "Fake gotohp processes overlapped in time" $overlap
    Write-Host "    (6 x 1.5s uploads finished in $([Math]::Round($elapsed,1))s with 3 slots)" -ForegroundColor DarkGray

    Assert-Condition "Successful uploads record last-write ticks" (@($script:saved | Where-Object { $_.Ticks -gt 0 }).Count -eq 6)
    Assert-Condition "In-flight set is empty after completion" ($script:inFlight.Count -eq 0)

    Write-Host "`nTest Set 2: JFIF uploaded as .jpg copy" -ForegroundColor Yellow
    $jfifCall = $calls | Where-Object { $_ -like "*scan.jpg|*" }
    Assert-Condition "JFIF file was sent to gotohp with a .jpg extension" ([bool]$jfifCall) ($calls -join " ; ")
    Assert-Condition "The .jpg copy existed while uploading" ($jfifCall -and $jfifCall.EndsWith("|True"))
    $tempCopy = ($jfifCall.Split('|'))[2]
    Assert-Condition "Temporary .jpg copy is removed afterwards" (-not [System.IO.File]::Exists($tempCopy)) $tempCopy
    Assert-Condition "Upload is recorded under the original .jfif path" (@($script:saved | Where-Object { $_.Path -eq $jfif }).Count -eq 1)
    Assert-Condition "Original .jfif file is untouched" ([System.IO.File]::Exists($jfif))
} finally {
    Remove-Item -LiteralPath $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host "`n  Passed: $passed  Failed: $failed" -ForegroundColor $(if ($failed -eq 0) { "Green" } else { "Red" })
if ($failed -gt 0) { exit 1 } else { exit 0 }
