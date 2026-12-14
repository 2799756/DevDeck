$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
$env:Path="$PSScriptRoot\.tools\go\bin;$env:Path"
npm.cmd --prefix frontend ci
if ($LASTEXITCODE) { throw 'npm ci failed' }
npm.cmd --prefix frontend run build
if ($LASTEXITCODE) { throw 'frontend failed' }
go test ./...
if ($LASTEXITCODE) { throw 'tests failed' }
go build -tags production -ldflags '-s -w -H windowsgui' -o build/DevDeck.exe .
if ($LASTEXITCODE) { throw 'build failed' }
