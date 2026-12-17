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
go build -trimpath -ldflags '-s -w -H windowsgui' -o $OutputPath .
if ($LASTEXITCODE) { throw 'native build failed' }
