param([string]$OutputPath = 'build/DevDeck-Lite.exe')
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
$env:Path="$PSScriptRoot\.tools\go\bin;$env:Path"
go test ./...
if ($LASTEXITCODE) { throw 'native tests failed' }
go build -trimpath -ldflags '-s -w -H windowsgui' -o $OutputPath .
if ($LASTEXITCODE) { throw 'native build failed' }
