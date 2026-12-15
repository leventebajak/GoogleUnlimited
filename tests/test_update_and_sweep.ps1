# =====================================================================
# Regression Test Suite: Issue #10 & Issue #11 (Update App & Resource Optimization)
# =====================================================================
$ErrorActionPreference = "Stop"

Write-Host "==========================================================" -ForegroundColor Cyan
Write-Host "  TEST SUITE: Issue #10 & #11 Update App & Sweep Optimization" -ForegroundColor Green
Write-Host "==========================================================" -ForegroundColor Cyan

$passed = 0
$failed = 0

function Assert-Condition([string]$testName, [bool]$condition, [string]$detail = "") {
    if ($condition) {
        Write-Host "  [PASS] $testName" -ForegroundColor Green
        $script:passed++
    } else {
        Write-Host "  [FAIL] ${testName}: $detail" -ForegroundColor Red
        $script:failed++
    }
}

$repoRoot = Split-Path -Parent $PSScriptRoot
$watchScript = Join-Path $repoRoot "WatchAndUpload.ps1"
$batScript = Join-Path $repoRoot "GoogleUnlimited.bat"
$shScript = Join-Path $repoRoot "google-unlimited.sh"

# ---------------------------------------------------------------------
# Test Set 1: Issue #11 Sweep & Startup Optimization
# ---------------------------------------------------------------------
Write-Host "`nTest Set 1: Issue #11 Resource Optimization & Sweep Tuning" -ForegroundColor Yellow

$scriptContent = [System.IO.File]::ReadAllText($watchScript)

# Check sweep interval constant is 900 seconds (15 minutes)
$hasSweepConst = $scriptContent -match '\$script:SWEEP_INTERVAL_SECS\s*=\s*900'
Assert-Condition "Sweep interval is configured to 900 seconds (15 minutes)" $hasSweepConst

# Check safety sweep uses the de-duplicating parallel scanner (never forced)
$hasSweepDuplicateCheck = $scriptContent -match 'Invoke-MediaScan\s+-Dirs\s+\$script:WATCH_DIRS\s+-Force\s+\$false'
Assert-Condition "Safety sweep checks deduplication before logging and invoking upload" $hasSweepDuplicateCheck

# Check startup scan uses the parallel scanner, honouring -ForceResync
$hasStartupDuplicateCheck = $scriptContent -match 'Invoke-MediaScan\s+-Dirs\s+\$script:WATCH_DIRS\s+-Force\s+\(\[bool\]\$ForceResync\)'
Assert-Condition "Startup scan filters out already uploaded files to prevent redundant passes" $hasStartupDuplicateCheck

# Check scanner falls back to the full duplicate check when the DB is unavailable
$hasScanFallback = $scriptContent -match '"check"\s*\{\s*if\s*\(\$Force\s*-or\s*\(-not\s*\(Test-IsDuplicateUpload\s*\$item\.Path\)'
Assert-Condition "Scanner falls back to Test-IsDuplicateUpload when it cannot read the database" $hasScanFallback

# Check Garbage Collection hint is present after sweep
$hasGcHint = $scriptContent -match '\[System\.GC\]::Collect\(\)'
Assert-Condition "Sweep loop contains GC cleanup hint for long-running sessions" $hasGcHint

# ---------------------------------------------------------------------
# Test Set 2: Issue #10 Application Update Functionality & Config Safety
# ---------------------------------------------------------------------
Write-Host "`nTest Set 2: Issue #10 Application Update & Config Preservation" -ForegroundColor Yellow

# Verify parameter and function presence in WatchAndUpload.ps1
$hasUpdateParam = $scriptContent -match '\[switch\]\$UpdateApp'
Assert-Condition "WatchAndUpload.ps1 contains -UpdateApp parameter" $hasUpdateParam

$hasUpdateFunc = $scriptContent -match 'function Update-Application'
Assert-Condition "WatchAndUpload.ps1 defines Update-Application function" $hasUpdateFunc

# Verify config preservation logic in Update-Application
$hasConfigProtection = $scriptContent -match '\$protectedFiles\s*=\s*@\("gotohp\.config"'
Assert-Condition "Update-Application explicitly protects gotohp.config, watch_dirs.txt, gphotos.db" $hasConfigProtection

# Test running -UpdateApp in a child process, inside a throwaway clone so the real
# working copy is never fetched, merged or otherwise touched by the updater
function Invoke-UpdateInClone([string]$cloneDir) {
    $psExe = if (Get-Command pwsh -ErrorAction SilentlyContinue) { "pwsh" } else { "powershell.exe" }
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $psExe
    $psi.Arguments = "-NoProfile -ExecutionPolicy Bypass -File `"$(Join-Path $cloneDir 'WatchAndUpload.ps1')`" -UpdateApp"
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.UseShellExecute = $false
    $psi.CreateNoWindow = $true
    $proc = [System.Diagnostics.Process]::Start($psi)
    $errTask = $proc.StandardError.ReadToEndAsync()
    $out = $proc.StandardOutput.ReadToEnd()
    $proc.WaitForExit()
    return [pscustomobject]@{ ExitCode = $proc.ExitCode; Out = $out; Err = $errTask.Result }
}

if (Get-Command git -ErrorAction SilentlyContinue) {
    $cloneDir = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_update_clone_" + [guid]::NewGuid().ToString("N"))
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        & git clone --quiet --no-hardlinks $repoRoot $cloneDir 2>$null
        # Test the working-tree version of the script, committed inside the clone only
        Copy-Item -LiteralPath $watchScript -Destination (Join-Path $cloneDir "WatchAndUpload.ps1") -Force
        & git -C $cloneDir -c user.name=test -c user.email=test@example.invalid commit --quiet -am "test: working tree script" 2>$null | Out-Null

        $r = Invoke-UpdateInClone $cloneDir
        Assert-Condition "-UpdateApp exits with code 0" ($r.ExitCode -eq 0) "Exit code: $($r.ExitCode), Error: $($r.Err)"
        Assert-Condition "-UpdateApp output mentions updater header" ($r.Out -match "Google Unlimited Photos - Application Updater")
        Assert-Condition "-UpdateApp output reports configurations preserved" ($r.Out -match "Configuration.*preserved") $r.Out

        # Local edits to tracked files must block the update instead of being stashed
        Add-Content -LiteralPath (Join-Path $cloneDir "README.md") -Value "local edit"
        $r2 = Invoke-UpdateInClone $cloneDir
        Assert-Condition "-UpdateApp refuses to update over local changes" ($r2.Out -match "Local changes to tracked files") $r2.Out
        $stillThere = (Get-Content -LiteralPath (Join-Path $cloneDir "README.md") -Raw) -match "local edit"
        $stashList = ((& git -C $cloneDir stash list) | Out-String).Trim()
        Assert-Condition "Local changes are left in place (no stash)" ($stillThere -and -not $stashList) "stash: $stashList"
    } finally {
        $ErrorActionPreference = $prevEap
        Remove-Item -LiteralPath $cloneDir -Recurse -Force -ErrorAction SilentlyContinue
    }
} else {
    Write-Host "  [SKIP] git not available: -UpdateApp run test skipped" -ForegroundColor Gray
}

$hasNoStash = $scriptContent -notmatch '& git stash'
Assert-Condition "Updater never stashes local changes" $hasNoStash
$hasShaPin = $scriptContent -match 'raw\.githubusercontent\.com/\$repo/\$sha/'
Assert-Condition "Standalone updater downloads from a pinned commit" $hasShaPin

# Verify GoogleUnlimited.bat has option 11 and update arg
$batContent = [System.IO.File]::ReadAllText($batScript)
$hasBatMenu = $batContent -match '\[11\] Check / Update Application'
Assert-Condition "GoogleUnlimited.bat menu includes option [11] for updates" $hasBatMenu

$hasBatArg = $batContent -match 'if /i "%arg%"=="update" goto update_app'
Assert-Condition "GoogleUnlimited.bat CLI dispatcher accepts 'update' argument" $hasBatArg

# Verify google-unlimited.sh has update command and function
$shContent = [System.IO.File]::ReadAllText($shScript)
$hasShUpdate = $shContent -match 'do_update\(\)'
Assert-Condition "google-unlimited.sh defines do_update() function" $hasShUpdate

$hasShDispatch = $shContent -match 'update\|--update\|upgrade\|--upgrade\)'
Assert-Condition "google-unlimited.sh CLI dispatcher accepts 'update' command" $hasShDispatch

# ---------------------------------------------------------------------
# Test Set 3: Issue #13 Subfolder Event Detection During Live Watch
# ---------------------------------------------------------------------
Write-Host "`nTest Set 3: Issue #13 Subfolder Event Detection During Live Watch" -ForegroundColor Yellow

$hasSubfolderWatchPs1 = $scriptContent -match 'Get-ChildItem -LiteralPath \$evPath -File -Recurse'
Assert-Condition "Process-WatchEvent recursively scans subfolder additions in WatchAndUpload.ps1" $hasSubfolderWatchPs1

$hasSubfolderWatchSh = $shContent -match 'find "\$fpath" -type f -print0'
Assert-Condition "invoke_upload recursively discovers subfolder files in google-unlimited.sh" $hasSubfolderWatchSh

# ---------------------------------------------------------------------
# Test Set 4: Issue #16 ARM64/aarch64 Support & Issue #12/#15 Album Flag
# ---------------------------------------------------------------------
Write-Host "`nTest Set 4: Issue #16 ARM64 Build/Selection & Issue #12/#15 Album Flag" -ForegroundColor Yellow

$hasArm64Skip = $shContent -match '\*_amd64\)'
Assert-Condition "google-unlimited.sh get_gotohp_bin skips mismatched amd64 binary on aarch64" $hasArm64Skip

$hasArm64Build = $shContent -match 'GOARCH=arm64 go build -tags cli'
Assert-Condition "google-unlimited.sh do_setup builds gotohp-cli_arm64 from source on aarch64" $hasArm64Build

$hasPsAlbumParam = $scriptContent -match '\[string\]\$Album\s*=\s*""'
Assert-Condition "WatchAndUpload.ps1 exposes -Album parameter" $hasPsAlbumParam

$hasPsAlbumArg = $scriptContent -match '@\("--album",\s*\$Album\)'
Assert-Condition "WatchAndUpload.ps1 forwards --album flag to gotohp-cli" $hasPsAlbumArg

$hasShAlbum = $shContent -match '--album\|-a\)'
Assert-Condition "google-unlimited.sh supports --album/-a flag" $hasShAlbum

Write-Host "`n==========================================================" -ForegroundColor Cyan
Write-Host "  RESULTS: $passed Passed, $failed Failed" -ForegroundColor $(if ($failed -eq 0) { "Green" } else { "Red" })
Write-Host "==========================================================" -ForegroundColor Cyan

if ($failed -gt 0) {
    exit 1
}
exit 0
