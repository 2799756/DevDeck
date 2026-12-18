# Build locally. Only initialize the running copy on first use.
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
    npm.cmd --prefix workbench run build
    if ($LASTEXITCODE) { throw 'Workbench build failed' }
    & .\.tools\go\bin\go.exe build -trimpath -ldflags '-s -w -H windowsgui' -o build/DevDeck-Lite.exe .
    if ($LASTEXITCODE) { throw 'Build failed. If build/DevDeck-Lite.exe is running, exit it and retry.' }
    $run = 'build/run/DevDeck-Lite.exe'
    if (!(Test-Path -LiteralPath $run)) {
        New-Item -ItemType Directory -Force -Path build/run | Out-Null
        Copy-Item -LiteralPath build/WebView2Loader.dll -Destination build/run/
        Copy-Item -LiteralPath build/DevDeck-Lite.exe -Destination $run
        Write-Output "Ready to launch: $PSScriptRoot/$run"
    } else {
        Write-Output 'Build ready. Restart and update from DevDeck settings.'
    }
} finally {
    Pop-Location
}
