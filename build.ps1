param([string]$OutputPath = 'build/DevDeck-Lite.exe', [switch]$SkipWorkbench)
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
$env:Path="$PSScriptRoot\.tools\go\bin;$env:Path"
if (!$SkipWorkbench) {
    if (!(Test-Path 'workbench/node_modules/.bin/tsc.cmd')) {
        npm.cmd --prefix workbench ci --ignore-scripts --no-audit --no-fund
        if ($LASTEXITCODE) { throw 'workbench dependencies failed' }
    }
    npm.cmd --prefix workbench test
    if ($LASTEXITCODE) { throw 'workbench tests failed' }
    npm.cmd --prefix workbench run build
    if ($LASTEXITCODE) { throw 'workbench build failed' }
}
go mod verify
if ($LASTEXITCODE) { throw 'Go module verification failed' }
go test -mod=readonly ./...
if ($LASTEXITCODE) { throw 'native tests failed' }
go vet ./...
if ($LASTEXITCODE) { throw 'native vet failed' }
$outDir = Split-Path -Parent ($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputPath))
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
# 在编译前保留上一份报告，按 UTC 时间和随机标识区分每次构建。
$report = "$OutputPath.verify.json"
$history = Join-Path $outDir 'verification'
New-Item -ItemType Directory -Path $history -Force | Out-Null
if (Test-Path -LiteralPath $report -PathType Leaf) {
    $previous = Get-Item -LiteralPath $report
    $name = '{0}-{1}-{2}.json' -f (Split-Path -Leaf $OutputPath),$previous.LastWriteTimeUtc.ToString('yyyyMMdd-HHmmssfff'),[guid]::NewGuid().ToString('N')
    Copy-Item -LiteralPath $report -Destination (Join-Path $history $name) -ErrorAction Stop
}
$record = [ordered]@{
    time = [DateTime]::UtcNow.ToString('o')
    status = 'pending'
    stage = 'compile'
    target = (Split-Path -Leaf $OutputPath)
    toolchain = (go version)
    sha256 = $null
}
try {
    $record | ConvertTo-Json | Set-Content -LiteralPath $report -Encoding UTF8
    go build -trimpath -ldflags '-s -w -H windowsgui' -o $OutputPath .
    if ($LASTEXITCODE) { throw 'native build failed' }
    $record.stage = 'initial-hash'
    $record.sha256 = (Get-FileHash -LiteralPath $OutputPath -ErrorAction Stop).Hash
    $record.stage = 'post-build-check'
    $record | ConvertTo-Json | Set-Content -LiteralPath $report -Encoding UTF8
    $clock = [Diagnostics.Stopwatch]::StartNew()
    do {
        Start-Sleep -Seconds 1
        if (!(Test-Path -LiteralPath $OutputPath -PathType Leaf)) {
            $record['missingObservedMs'] = $clock.ElapsedMilliseconds
            throw 'Executable missing after compilation. Review security logs.'
        }
    } while ($clock.Elapsed.TotalSeconds -lt 10)
    if ((Get-FileHash -LiteralPath $OutputPath -ErrorAction Stop).Hash -ne $record.sha256) { throw "Build output changed: $OutputPath" }
    $record.status = 'files-intact'
} catch {
    $record.status = 'failed'
    $record['error'] = $_.Exception.Message
    throw
} finally {
    $record['finishedUtc'] = [DateTime]::UtcNow.ToString('o')
    $record | ConvertTo-Json | Set-Content -LiteralPath $report -Encoding UTF8
}
