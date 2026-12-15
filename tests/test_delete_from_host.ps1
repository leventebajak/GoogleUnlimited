$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$watchScript = Join-Path $repoRoot "WatchAndUpload.ps1"
$tokens = $null
$parseErrors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile($watchScript, [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count -gt 0) {
    throw "WatchAndUpload.ps1 contains parse errors: $($parseErrors -join '; ')"
}

foreach ($functionName in @("Test-DeleteFromHostEnabled", "Remove-UploadedSourceFile")) {
    $functionAst = $ast.Find({
        param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $functionName
    }, $true)
    if (-not $functionAst) { throw "Could not find function $functionName in WatchAndUpload.ps1" }
    Invoke-Expression $functionAst.Extent.Text
}

$tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("gotohp_delete_test_" + [guid]::NewGuid().ToString("N"))
[System.IO.Directory]::CreateDirectory($tempDir) | Out-Null
$script:DELETE_FROM_HOST = $false
$script:logMessages = [System.Collections.Generic.List[string]]::new()
function Write-Log([string]$message, [string]$level) {
    $script:logMessages.Add("$level|$message")
}

function Assert-Condition([string]$name, [bool]$condition) {
    if (-not $condition) { throw "FAIL: $name" }
    Write-Host "[PASS] $name" -ForegroundColor Green
}

try {
    $trueConfig = Join-Path $tempDir "true.config"
    [System.IO.File]::WriteAllText($trueConfig, "preferences:`n    delete_from_host: true`n")
    Assert-Condition "Reads enabled delete_from_host setting" (Test-DeleteFromHostEnabled $trueConfig)

    $falseConfig = Join-Path $tempDir "false.config"
    [System.IO.File]::WriteAllText($falseConfig, "preferences:`n    delete_from_host: false`n")
    Assert-Condition "Keeps deletion disabled when config says false" (-not (Test-DeleteFromHostEnabled $falseConfig))

    $filePath = Join-Path $tempDir "photo.jpg"
    [System.IO.File]::WriteAllText($filePath, "uploaded")
    $fileInfo = Get-Item -LiteralPath $filePath
    Remove-UploadedSourceFile $filePath $fileInfo.Length $fileInfo.LastWriteTimeUtc
    Assert-Condition "Does not delete when setting is disabled" ([System.IO.File]::Exists($filePath))

    $script:DELETE_FROM_HOST = $true
    Remove-UploadedSourceFile $filePath $fileInfo.Length $fileInfo.LastWriteTimeUtc
    Assert-Condition "Deletes unchanged source after confirmed upload" (-not [System.IO.File]::Exists($filePath))

    $changedPath = Join-Path $tempDir "changed.jpg"
    [System.IO.File]::WriteAllText($changedPath, "original")
    $originalInfo = Get-Item -LiteralPath $changedPath
    $originalLength = $originalInfo.Length
    $originalLastWriteUtc = $originalInfo.LastWriteTimeUtc
    [System.IO.File]::WriteAllText($changedPath, "changed content")
    Remove-UploadedSourceFile $changedPath $originalLength $originalLastWriteUtc
    Assert-Condition "Retains source changed during upload" ([System.IO.File]::Exists($changedPath))
} finally {
    Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
}
