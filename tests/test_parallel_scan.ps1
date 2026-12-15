# =====================================================================
# Regression Test Suite: Parallel startup scanner (Invoke-MediaScan)
# Verifies classification (new / unchanged / changed / dual-boot), timestamp
# backfill, nested-root de-duplication, excluded extensions and ForceResync.
# =====================================================================
$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$watchScript = Join-Path $repoRoot "WatchAndUpload.ps1"

Import-Module (Join-Path $repoRoot "Modules\PSSQLite\PSSQLite.psd1") -ErrorAction Stop

$tokens = $null
$parseErrors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile($watchScript, [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count -gt 0) { throw "WatchAndUpload.ps1 contains parse errors: $($parseErrors -join '; ')" }

foreach ($functionName in @("Get-FileHashSafe", "Test-IsSymlinkOrJunction", "Get-ScanRoots", "Save-LastWriteTicks", "Invoke-MediaScan")) {
    $functionAst = $ast.Find({
        param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $functionName
    }, $true)
    if (-not $functionAst) { throw "Could not find function $functionName" }
    Invoke-Expression $functionAst.Extent.Text
}
$workerAst = $ast.Find({
    param($node)
    $node -is [System.Management.Automation.Language.AssignmentStatementAst] -and $node.Left.Extent.Text -eq '$script:ScanWorker'
}, $true)
if (-not $workerAst) { throw "Could not find `$script:ScanWorker" }
Invoke-Expression $workerAst.Extent.Text

$passed = 0
$failed = 0
function Assert-Condition([string]$name, [bool]$condition, [string]$detail = "") {
    if ($condition) { Write-Host "  [PASS] $name" -ForegroundColor Green; $script:passed++ }
    else { Write-Host "  [FAIL] ${name}: $detail" -ForegroundColor Red; $script:failed++ }
}

$script:logs = New-Object 'System.Collections.Generic.List[string]'
function Write-Log([string]$msg, [string]$level = "INFO") { $script:logs.Add("$level|$msg") }
$script:dualSaved = New-Object 'System.Collections.Generic.List[string]'
function Save-Upload { param($path, $mediaKey, $fileName, $fileSize, $contentHash, $lastWriteTicks) $script:dualSaved.Add($path); return $true }
function Test-IsDuplicateUpload([string]$p) { return $false }
function Test-IsPermanentlyFailed([string]$p) { return $false }

$tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_scan_test_" + [guid]::NewGuid().ToString("N"))
$otherRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_scan_other_" + [guid]::NewGuid().ToString("N"))
try {
    foreach ($d in @("a", "b\sub\deep", "c", "Modules")) { [System.IO.Directory]::CreateDirectory((Join-Path $tempRoot $d)) | Out-Null }
    [System.IO.Directory]::CreateDirectory($otherRoot) | Out-Null

    $rng = New-Object System.Random 42
    function New-RandomFile([string]$path, [int]$size = 20480) {
        $bytes = New-Object byte[] $size
        $rng.NextBytes($bytes)
        [System.IO.File]::WriteAllBytes($path, $bytes)
        [System.IO.File]::SetLastWriteTimeUtc($path, [DateTime]::UtcNow.AddMinutes(-5))
        return (New-Object System.IO.FileInfo($path))
    }

    $newJpg     = New-RandomFile (Join-Path $tempRoot "a\new.jpg")
    $sameJpg    = New-RandomFile (Join-Path $tempRoot "a\known_same.jpg")
    $noTicksJpg = New-RandomFile (Join-Path $tempRoot "a\known_noticks.jpg")
    $changedJpg = New-RandomFile (Join-Path $tempRoot "a\changed.jpg")
    $dualJpg    = New-RandomFile (Join-Path $tempRoot "b\sub\deep\dual.jpg")
    $null       = New-RandomFile (Join-Path $tempRoot "c\vector.svg")
    $null       = New-RandomFile (Join-Path $tempRoot "c\favicon.ico")
    $jfif       = New-RandomFile (Join-Path $tempRoot "c\photo.jfif")
    $null       = New-RandomFile (Join-Path $tempRoot "Modules\skip.jpg")

    $script:DB = Join-Path $tempRoot "test.db"
    Invoke-SqliteQuery -DataSource $script:DB -Query @"
PRAGMA journal_mode=WAL;
CREATE TABLE uploads (path TEXT PRIMARY KEY, media_key TEXT, uploaded_at TEXT, file_name TEXT, file_size INTEGER, content_hash TEXT, last_write_ticks INTEGER);
CREATE TABLE failed_uploads (path TEXT PRIMARY KEY, file_size INTEGER, last_write_ticks INTEGER, reason TEXT, failed_at TEXT);
"@ | Out-Null
    $ins = "INSERT INTO uploads(path, media_key, file_name, file_size, content_hash, last_write_ticks) VALUES(@p,'k',@n,@s,@h,@t)"
    Invoke-SqliteQuery -DataSource $script:DB -Query $ins -SqlParameters @{ p = $sameJpg.FullName; n = $sameJpg.Name; s = $sameJpg.Length; h = "deadbeef"; t = $sameJpg.LastWriteTimeUtc.Ticks } | Out-Null
    Invoke-SqliteQuery -DataSource $script:DB -Query $ins -SqlParameters @{ p = $noTicksJpg.FullName; n = $noTicksJpg.Name; s = $noTicksJpg.Length; h = (Get-FileHashSafe $noTicksJpg.FullName); t = [DBNull]::Value } | Out-Null
    Invoke-SqliteQuery -DataSource $script:DB -Query $ins -SqlParameters @{ p = $changedJpg.FullName; n = $changedJpg.Name; s = $changedJpg.Length; h = ("0" * 64); t = 1 } | Out-Null
    Invoke-SqliteQuery -DataSource $script:DB -Query $ins -SqlParameters @{ p = "/mnt/linux/photos/dual.jpg"; n = $dualJpg.Name; s = $dualJpg.Length; h = (Get-FileHashSafe $dualJpg.FullName); t = [DBNull]::Value } | Out-Null

    $script:EXT = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    foreach ($e in @(".jpg", ".jpeg", ".jfif", ".png", ".mp4")) { $null = $script:EXT.Add($e) }
    $script:SCAN_THREADS = 4
    $script:dbMutex = New-Object System.Threading.Mutex($false)

    Write-Host "`nTest Set 1: Classification" -ForegroundColor Yellow
    $found = New-Object 'System.Collections.Generic.List[string]'
    $idleCalls = 0
    $summary = Invoke-MediaScan -Dirs @($tempRoot, (Join-Path $tempRoot "a"), $otherRoot) -Force $false `
        -OnNewFile { param($item) $found.Add($item.Path) } -OnIdle { $script:idleCalls++ }

    $names = @($found | ForEach-Object { [System.IO.Path]::GetFileName($_) } | Sort-Object)
    Assert-Condition "New file is reported" ($names -contains "new.jpg") ($names -join ",")
    Assert-Condition "Same-size file with different content is reported" ($names -contains "changed.jpg") ($names -join ",")
    Assert-Condition "JFIF file is reported" ($names -contains "photo.jfif") ($names -join ",")
    Assert-Condition "Unchanged file (size + timestamp match) is skipped" (-not ($names -contains "known_same.jpg"))
    Assert-Condition "Unchanged file without timestamp is skipped after hash check" (-not ($names -contains "known_noticks.jpg"))
    Assert-Condition "SVG/ICO files are ignored" (-not ($names -contains "vector.svg") -and -not ($names -contains "favicon.ico"))
    Assert-Condition "Files under \Modules\ are ignored" (-not ($names -contains "skip.jpg"))
    Assert-Condition "Nested watch roots are not scanned twice" ($found.Count -eq ($found | Select-Object -Unique).Count) ($found -join ",")
    Assert-Condition "Exactly three new files" ($found.Count -eq 3) ($names -join ",")
    Assert-Condition "Dual-boot duplicate is recorded instead of uploaded" ($script:dualSaved.Count -eq 1 -and $script:dualSaved[0] -eq $dualJpg.FullName) ($script:dualSaved -join ",")
    Assert-Condition "known_same.jpg was not hashed (only 3 hashes: noticks, changed, dual)" ($summary.Hashed -eq 3) "Hashed=$($summary.Hashed)"
    Assert-Condition "Summary counts media files" ($summary.Media -eq 6) "Media=$($summary.Media)"

    $ticksRow = Invoke-SqliteQuery -DataSource $script:DB -Query "SELECT last_write_ticks FROM uploads WHERE path = @p" -SqlParameters @{ p = $noTicksJpg.FullName }
    Assert-Condition "Timestamp backfilled after hash verification" ([long]$ticksRow.last_write_ticks -eq $noTicksJpg.LastWriteTimeUtc.Ticks)

    Write-Host "`nTest Set 2: Second scan skips hashing" -ForegroundColor Yellow
    $found.Clear()
    $summary2 = Invoke-MediaScan -Dirs @($tempRoot) -Force $false -OnNewFile { param($item) $found.Add($item.Path) } -OnIdle $null
    Assert-Condition "Backfilled file is no longer hashed" ($summary2.Hashed -eq 2) "Hashed=$($summary2.Hashed)"

    Write-Host "`nTest Set 2b: Permanently failed files" -ForegroundColor Yellow
    Invoke-SqliteQuery -DataSource $script:DB -Query "INSERT INTO failed_uploads(path, file_size, last_write_ticks, reason) VALUES(@p,@s,@t,'refused')" `
        -SqlParameters @{ p = $newJpg.FullName; s = $newJpg.Length; t = $newJpg.LastWriteTimeUtc.Ticks } | Out-Null
    $found.Clear()
    $summary3 = Invoke-MediaScan -Dirs @($tempRoot) -Force $false -OnNewFile { param($item) $found.Add($item.Path) } -OnIdle $null
    Assert-Condition "Unchanged permanently failed file is skipped" (-not ($found -contains $newJpg.FullName) -and $summary3.Failed -eq 1) "Failed=$($summary3.Failed)"
    [System.IO.File]::SetLastWriteTimeUtc($newJpg.FullName, [DateTime]::UtcNow.AddMinutes(-1))
    $found.Clear()
    $null = Invoke-MediaScan -Dirs @($tempRoot) -Force $false -OnNewFile { param($item) $found.Add($item.Path) } -OnIdle $null
    Assert-Condition "Failed file is retried once it changes" ($found -contains $newJpg.FullName)

    Write-Host "`nTest Set 3: ForceResync" -ForegroundColor Yellow
    $found.Clear()
    $null = Invoke-MediaScan -Dirs @($tempRoot) -Force $true -OnNewFile { param($item) $found.Add($item.Path) } -OnIdle $null
    Assert-Condition "ForceResync reports every eligible media file" ($found.Count -eq 6) "Count=$($found.Count)"

    Write-Host "`nTest Set 4: Missing database falls back to per-file check" -ForegroundColor Yellow
    $found.Clear()
    $script:DB = Join-Path $tempRoot "no_such_dir\missing.db"
    $null = Invoke-MediaScan -Dirs @($tempRoot) -Force $false -OnNewFile { param($item) $found.Add($item.Path) } -OnIdle $null
    Assert-Condition "Fallback still reports files via Test-IsDuplicateUpload" ($found.Count -eq 6) "Count=$($found.Count)"
    if ($failed -gt 0) { $script:logs | ForEach-Object { Write-Host "    log: $_" -ForegroundColor DarkGray } }
} finally {
    try { [System.Data.SQLite.SQLiteConnection]::ClearAllPools() } catch {}
    [GC]::Collect(); [GC]::WaitForPendingFinalizers()
    Remove-Item -LiteralPath $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $otherRoot -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host "`n  Passed: $passed  Failed: $failed" -ForegroundColor $(if ($failed -eq 0) { "Green" } else { "Red" })
if ($failed -gt 0) { exit 1 } else { exit 0 }
