# =====================================================================
# Produces internal/store/testdata/windows_watcher.db: a gphotos.db written by the
# real WatchAndUpload.ps1 (with a compiled fake gotohp, nothing is sent to Google).
# The Go tests open it to prove the Go version reads and extends the same history.
#
# Media files are deterministic (see fixtureBytes in internal/store/compat_test.go):
#   file i (1..4) is named IMG_000i.jpg, 20000+i*1000 bytes, byte k = (k*7 + i) mod 251
# Run from the repo root:  pwsh -NoProfile -File tests/make_db_fixture.ps1
# With -Output X.db -KeepMedia DIR the DB goes to X.db and the media files are kept in DIR
# (timestamps preserved, DB paths pointing at them): CI uses this to check that the Go
# version sees every file as unchanged without hashing it.
# =====================================================================
param([string]$Output = "", [string]$KeepMedia = "")
$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot
$root = Join-Path ([System.IO.Path]::GetTempPath()) ("gu_fixture_" + [guid]::NewGuid().ToString("N"))
$install = Join-Path $root "install"
$media = Join-Path $root "media"
$psExe = (Get-Process -Id $PID).Path
$winPs = Join-Path $env:SystemRoot "System32\WindowsPowerShell\v1.0\powershell.exe"
$watcher = $null
# -StopWatcher stops every watcher on the machine: never run while a real one is active
$real = @(Get-CimInstance Win32_Process | Where-Object {
    $_.ProcessId -ne $PID -and ($_.Name -eq "powershell.exe" -or $_.Name -eq "pwsh.exe") -and
    $_.CommandLine -match '(?i)WatchAndUpload\.ps1'
})
if ($real.Count -gt 0) { throw "A real watcher is running (PID $($real[0].ProcessId)); stop it first" }
try {
    foreach ($d in @($install, $media)) { [System.IO.Directory]::CreateDirectory($d) | Out-Null }
    Copy-Item -LiteralPath (Join-Path $repoRoot "WatchAndUpload.ps1") -Destination $install
    Copy-Item -LiteralPath (Join-Path $repoRoot "Modules") -Destination $install -Recurse

    $fakeSrc = Join-Path $root "FakeGotohp.cs"
    [System.IO.File]::WriteAllText($fakeSrc, @'
using System; using System.IO; using System.Linq; using System.Text;
public static class FakeGotohp {
    static string Esc(string s) { return s.Replace("\\", "\\\\").Replace("\"", "\\\""); }
    public static int Main(string[] args) {
        if (args.Contains("creds")) { if (args.Contains("list")) Console.WriteLine("* test@example.invalid"); return 0; }
        if (!args.Contains("upload")) return 0;
        var files = args.Where(a => File.Exists(a)).ToArray();
        foreach (var f in files) { File.ReadAllBytes(f); File.ReadAllBytes(f); }
        var sb = new StringBuilder("{\"total\":" + files.Length + ",\"results\":[");
        for (int i = 0; i < files.Length; i++) {
            if (i > 0) sb.Append(",");
            sb.Append("{\"path\":\"" + Esc(files[i]) + "\",\"success\":true,\"mediaKey\":\"fake-" + Esc(Path.GetFileName(files[i])) + "\"}");
        }
        Console.WriteLine(sb.Append("]}").ToString());
        return 0;
    }
}
'@)
    $fakeExe = Join-Path $install "gotohp-cli.exe"
    & $winPs -NoProfile -Command "Add-Type -Path '$fakeSrc' -OutputType ConsoleApplication -OutputAssembly '$fakeExe'" 2>&1 | Out-Null
    if (-not [System.IO.File]::Exists($fakeExe)) { throw "Could not compile the fake gotohp" }

    [System.IO.File]::WriteAllLines((Join-Path $install "watch_dirs.txt"), @("# fixture", $media))
    for ($i = 1; $i -le 4; $i++) {
        $len = 20000 + $i * 1000
        $bytes = New-Object byte[] $len
        for ($k = 0; $k -lt $len; $k++) { $bytes[$k] = [byte](($k * 7 + $i) % 251) }
        $f = Join-Path $media ("IMG_000$i.jpg")
        [System.IO.File]::WriteAllBytes($f, $bytes)
        [System.IO.File]::SetLastWriteTimeUtc($f, [DateTime]::UtcNow.AddMinutes(-10))
    }

    $watcher = Start-Process -FilePath $psExe -WindowStyle Hidden -PassThru `
        -ArgumentList @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", (Join-Path $install "WatchAndUpload.ps1"))
    $stateFile = Join-Path $install "watcher_state.json"
    $deadline = [DateTime]::UtcNow.AddSeconds(90)
    while ([DateTime]::UtcNow -lt $deadline) {
        Start-Sleep -Milliseconds 700
        try { $st = [System.IO.File]::ReadAllText($stateFile) | ConvertFrom-Json } catch { continue }
        if ($st.phase -eq "watching") { break }
    }
    & $psExe -NoProfile -ExecutionPolicy Bypass -File (Join-Path $install "WatchAndUpload.ps1") -StopWatcher | Out-Null
    Start-Sleep -Seconds 2

    $dest = Join-Path $repoRoot "internal\store\testdata"
    [System.IO.Directory]::CreateDirectory($dest) | Out-Null
    $outFile = if ($Output) { $Output } else { Join-Path $dest "windows_watcher.db" }
    # Fold the WAL into the main file so the fixture is a single file
    Import-Module (Join-Path $install "Modules\PSSQLite\PSSQLite.psd1")
    Invoke-SqliteQuery -DataSource (Join-Path $install "gphotos.db") -Query "PRAGMA wal_checkpoint(TRUNCATE);" | Out-Null
    if ($KeepMedia) {
        [System.IO.Directory]::CreateDirectory($KeepMedia) | Out-Null
        foreach ($f in [System.IO.Directory]::GetFiles($media)) {
            $dst = Join-Path $KeepMedia ([System.IO.Path]::GetFileName($f))
            [System.IO.File]::Copy($f, $dst, $true)
            [System.IO.File]::SetLastWriteTimeUtc($dst, [System.IO.File]::GetLastWriteTimeUtc($f))
        }
        Invoke-SqliteQuery -DataSource (Join-Path $install "gphotos.db") -Query "UPDATE uploads SET path = REPLACE(path, @m, @k);" `
            -SqlParameters @{ m = $media; k = $KeepMedia } | Out-Null
    }
    # Replace the temp folder (it contains the local user name) with a neutral path
    Invoke-SqliteQuery -DataSource (Join-Path $install "gphotos.db") -Query @"
UPDATE uploads SET path = REPLACE(path, @r, 'C:\gu_fixture');
UPDATE retry_queue SET path = REPLACE(path, @r, 'C:\gu_fixture');
UPDATE failed_uploads SET path = REPLACE(path, @r, 'C:\gu_fixture');
UPDATE logs SET message = REPLACE(message, @r, 'C:\gu_fixture');
UPDATE logs SET message = REPLACE(message, @u, 'C:\Users\user');
VACUUM;
"@ -SqlParameters @{ r = $root; u = $env:USERPROFILE } | Out-Null
    Copy-Item -LiteralPath (Join-Path $install "gphotos.db") -Destination $outFile -Force
    $rows = Invoke-SqliteQuery -DataSource $outFile -Query "SELECT path, file_name, file_size, content_hash, last_write_ticks FROM uploads"
    $rows | Format-Table -AutoSize | Out-String | Write-Host
    Write-Host "Fixture written: $outFile ($(@($rows).Count) uploads)"
} finally {
    if ($watcher) { Stop-Process -Id $watcher.Id -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Milliseconds 500
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}
