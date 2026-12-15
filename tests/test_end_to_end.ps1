# =====================================================================
# End-to-end test: runs the real watcher in a throwaway installation with a
# compiled fake gotohp (lists an account; on upload reads each file twice, like
# the real CLI, and prints its JSON summary). Checks the startup scan, uploads,
# the live state shown by -StatusOnly, live pickup of a new file and -StopWatcher.
# Nothing is sent to Google Photos.
# =====================================================================
$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$passed = 0
$failed = 0
function Assert-Condition([string]$name, [bool]$condition, [string]$detail = "") {
    if ($condition) { Write-Host "  [PASS] $name" -ForegroundColor Green; $script:passed++ }
    else { Write-Host "  [FAIL] ${name}: $detail" -ForegroundColor Red; $script:failed++ }
}

# -StopWatcher stops every watcher on the machine: never run while a real one is active
$real = @(Get-CimInstance Win32_Process | Where-Object {
    $_.ProcessId -ne $PID -and ($_.Name -eq "powershell.exe" -or $_.Name -eq "pwsh.exe") -and
    $_.CommandLine -match '(?i)-File\s+"?[^"]*WatchAndUpload\.ps1'
})
if ($real.Count -gt 0) {
    Write-Host "  [SKIP] A real watcher is running (PID $($real[0].ProcessId)); end-to-end test skipped" -ForegroundColor Gray
    exit 0
}

$root = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_e2e_" + [guid]::NewGuid().ToString("N"))
$install = Join-Path $root "install"
$media = Join-Path $root "media"
$watcher = $null
$psExe = (Get-Process -Id $PID).Path
$winPs = Join-Path $env:SystemRoot "System32\WindowsPowerShell\v1.0\powershell.exe"

function Invoke-Install([string[]]$extraArgs) {
    $out = & $psExe -NoProfile -ExecutionPolicy Bypass -File (Join-Path $install "WatchAndUpload.ps1") @extraArgs 2>&1 | Out-String
    return $out
}

try {
    foreach ($d in @($install, $media, (Join-Path $media "sub"))) { [System.IO.Directory]::CreateDirectory($d) | Out-Null }
    Copy-Item -LiteralPath (Join-Path $repoRoot "WatchAndUpload.ps1") -Destination $install
    Copy-Item -LiteralPath (Join-Path $repoRoot "Modules") -Destination $install -Recurse

    # Compile the fake gotohp with Windows PowerShell (supports console-application output)
    $fakeSrc = Join-Path $root "FakeGotohp.cs"
    [System.IO.File]::WriteAllText($fakeSrc, @'
using System; using System.IO; using System.Linq; using System.Text; using System.Threading;
public static class FakeGotohp {
    static string Esc(string s) { return s.Replace("\\", "\\\\").Replace("\"", "\\\""); }
    public static int Main(string[] args) {
        if (args.Contains("creds")) {
            if (args.Contains("list")) Console.WriteLine("* test@example.invalid");
            return 0;
        }
        if (!args.Contains("upload")) { Console.WriteLine("fake gotohp"); return 0; }
        var files = args.Where(a => File.Exists(a)).ToArray();
        foreach (var f in files) File.ReadAllBytes(f);             // hash pass
        Thread.Sleep(300);
        var buf = new byte[262144];
        foreach (var f in files) {                                 // "send" pass, ~1 MB/s
            using (var fs = File.OpenRead(f)) { while (fs.Read(buf, 0, buf.Length) > 0) Thread.Sleep(250); }
        }
        var sb = new StringBuilder("{\"total\":" + files.Length + ",\"results\":[");
        for (int i = 0; i < files.Length; i++) {
            if (i > 0) sb.Append(",");
            sb.Append("{\"path\":\"" + Esc(files[i]) + "\",\"success\":true,\"mediaKey\":\"fake-" + Esc(Path.GetFileName(files[i])) + "\"}");
        }
        sb.Append("]}");
        Console.WriteLine(sb.ToString());
        return 0;
    }
}
'@)
    $fakeExe = Join-Path $install "gotohp-cli.exe"
    & $winPs -NoProfile -Command "Add-Type -Path '$fakeSrc' -OutputType ConsoleApplication -OutputAssembly '$fakeExe'" 2>&1 | Out-Null
    if (-not [System.IO.File]::Exists($fakeExe)) { throw "Could not compile the fake gotohp" }

    [System.IO.File]::WriteAllLines((Join-Path $install "watch_dirs.txt"), @("# test", $media))
    $rnd = New-Object System.Random 11
    for ($i = 1; $i -le 8; $i++) {
        $bytes = New-Object byte[] (3MB); $rnd.NextBytes($bytes)
        $sub = if ($i % 2) { $media } else { Join-Path $media "sub" }
        $f = Join-Path $sub "IMG_$i.jpg"
        [System.IO.File]::WriteAllBytes($f, $bytes)
        [System.IO.File]::SetLastWriteTimeUtc($f, [DateTime]::UtcNow.AddMinutes(-10))
    }

    Write-Host "`nTest Set 1: Startup sync through the real watcher" -ForegroundColor Yellow
    $logFile = Join-Path $root "watcher.log"
    $watcher = Start-Process -FilePath $psExe -WindowStyle Hidden -PassThru -RedirectStandardOutput $logFile `
        -ArgumentList @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", (Join-Path $install "WatchAndUpload.ps1"))

    $sawLiveUpload = $false; $statusDuring = ""
    $deadline = [DateTime]::UtcNow.AddSeconds(90)
    $stateFile = Join-Path $install "watcher_state.json"
    while ([DateTime]::UtcNow -lt $deadline) {
        Start-Sleep -Milliseconds 700
        if (-not [System.IO.File]::Exists($stateFile)) { continue }
        $st = $null
        try { $st = [System.IO.File]::ReadAllText($stateFile) | ConvertFrom-Json } catch { continue }
        if (-not $sawLiveUpload -and @($st.uploads).Count -gt 0) {
            $statusDuring = Invoke-Install @("-StatusOnly")
            $sawLiveUpload = $statusDuring -match "Upload progress" -and $statusDuring -match "->"
        }
        if ($st.phase -eq "watching") { break }
    }
    $finalState = [System.IO.File]::ReadAllText($stateFile) | ConvertFrom-Json
    Assert-Condition "Watcher reached the watching phase" ($finalState.phase -eq "watching") "phase=$($finalState.phase)"
    Assert-Condition "status showed live upload progress while uploading" $sawLiveUpload $statusDuring
    Assert-Condition "State file reports all 8 files uploaded" ($finalState.backlog.uploaded -eq 8) "uploaded=$($finalState.backlog.uploaded)"
    Assert-Condition "Scan count reported in the state file" ($finalState.scan.checked -eq 8) "checked=$($finalState.scan.checked)"

    $statusIdle = Invoke-Install @("-StatusOnly")
    Assert-Condition "status shows RUNNING and the watching phase" ($statusIdle -match "RUNNING" -and $statusIdle -match "watching for new files") $statusIdle
    Assert-Condition "status shows 8 uploads in the database" ($statusIdle -match "Total Uploaded Files : 8") $statusIdle
    $fs = [System.IO.File]::Open($logFile, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, [System.IO.FileShare]::ReadWrite)
    $log = (New-Object System.IO.StreamReader($fs)).ReadToEnd(); $fs.Dispose()
    Assert-Condition "Startup summary printed" ($log -match "Startup sync complete: 8 uploaded") ($log.Substring([Math]::Max(0, $log.Length - 1500)))

    Write-Host "`nTest Set 2: Live pickup of a new file" -ForegroundColor Yellow
    $newFile = Join-Path $media "IMG_new.jpg"
    $bytes = New-Object byte[] (1MB); $rnd.NextBytes($bytes)
    [System.IO.File]::WriteAllBytes($newFile, $bytes)
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    $picked = $false
    while ([DateTime]::UtcNow -lt $deadline -and -not $picked) {
        Start-Sleep -Seconds 1
        $picked = (Invoke-Install @("-StatusOnly")) -match "Total Uploaded Files : 9"
    }
    Assert-Condition "New file was uploaded by the live watcher" $picked

    Write-Host "`nTest Set 3: Stop" -ForegroundColor Yellow
    $stopOut = Invoke-Install @("-StopWatcher")
    Start-Sleep -Milliseconds 800
    Assert-Condition "Watcher process stopped" ($null -eq (Get-Process -Id $watcher.Id -ErrorAction SilentlyContinue)) $stopOut
    $statusAfter = Invoke-Install @("-StatusOnly")
    Assert-Condition "status reports STOPPED afterwards" ($statusAfter -match "STOPPED") $statusAfter
} finally {
    if ($watcher) { Stop-Process -Id $watcher.Id -Force -ErrorAction SilentlyContinue }
    Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -and $_.ExecutablePath.StartsWith($install, [System.StringComparison]::OrdinalIgnoreCase) } |
        ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Milliseconds 500
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host "`n  Passed: $passed  Failed: $failed" -ForegroundColor $(if ($failed -eq 0) { "Green" } else { "Red" })
if ($failed -gt 0) { exit 1 } else { exit 0 }
