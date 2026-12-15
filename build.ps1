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
# 直接从微软官方 NuGet 包提取目标架构的加载器，先校验包哈希再校验 DLL 签名。
$arch = @{'amd64'='x64';'386'='x86';'arm64'='arm64'}[(go env GOARCH)]
if (!$arch) { throw 'Unsupported WebView2 architecture' }
$version = '1.0.4402.50'
$packageHash = 'CE932A5FC2E49A050839434EEC3D31F8FF0B7CB8E2FFCC79CB541B256F4B1F2B'
$cache = Join-Path $PSScriptRoot ".tools/webview2/$version"
New-Item -ItemType Directory -Force -Path $cache | Out-Null
$package = Join-Path $cache 'sdk.nupkg'
if (!(Test-Path -LiteralPath $package -PathType Leaf)) {
    $uri = "https://api.nuget.org/v3-flatcontainer/microsoft.web.webview2/$version/microsoft.web.webview2.$version.nupkg"
    $download = [IO.Path]::GetTempFileName()
    try {
        Invoke-WebRequest -UseBasicParsing -Uri $uri -OutFile $download -TimeoutSec 90
        if ((Get-FileHash -LiteralPath $download).Hash -cne $packageHash) { throw 'WebView2 SDK download verification failed' }
        Copy-Item -LiteralPath $download -Destination $package
    } finally {
        Remove-Item -LiteralPath $download -ErrorAction SilentlyContinue
    }
}
if ((Get-FileHash -LiteralPath $package).Hash -cne $packageHash) { throw 'WebView2 SDK package verification failed' }
Add-Type -AssemblyName System.IO.Compression.FileSystem
$loader = Join-Path $cache "$arch.dll"
$zip = [IO.Compression.ZipFile]::OpenRead($package)
try {
    $entry = $zip.GetEntry("build/native/$arch/WebView2Loader.dll")
    if (!$entry) { throw 'Missing WebView2 native loader' }
    [IO.Compression.ZipFileExtensions]::ExtractToFile($entry,$loader,$true)
} finally {
    $zip.Dispose()
}
$signature = Get-AuthenticodeSignature -LiteralPath $loader
if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.GetNameInfo('SimpleName',$false) -ne 'Microsoft Corporation') {
    throw 'WebView2Loader.dll Microsoft signature verification failed'
}
$outDir = Split-Path -Parent ($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputPath))
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
Copy-Item -LiteralPath $loader -Destination (Join-Path $outDir 'WebView2Loader.dll') -Force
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
    webView2SDK = $version
    sdkSha256 = $packageHash
    sha256 = $null
    loaderSha256 = (Get-FileHash -LiteralPath $loader).Hash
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
    foreach ($file in @($OutputPath,(Join-Path $outDir 'WebView2Loader.dll'))) {
        $expected = if ($file -eq $OutputPath) { $record.sha256 } else { $record.loaderSha256 }
        if ((Get-FileHash -LiteralPath $file -ErrorAction Stop).Hash -ne $expected) { throw "Build output changed: $file" }
    }
    $record.status = 'files-intact'
} catch {
    $record.status = 'failed'
    $record['error'] = $_.Exception.Message
    throw
} finally {
    $record['finishedUtc'] = [DateTime]::UtcNow.ToString('o')
    $record | ConvertTo-Json | Set-Content -LiteralPath $report -Encoding UTF8
}
