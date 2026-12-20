#requires -Version 7.0
[CmdletBinding()]
param(
    [string]$RuntimeSourceDir = '',
    [string]$ReleaseDirectory = '',
    [string]$LocalProxy = '',
    [switch]$SkipUI
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

. (Join-Path $PSScriptRoot 'windows-common.ps1')
Add-Type -AssemblyName System.IO.Compression.FileSystem

$repository = Split-Path -Path $PSScriptRoot -Parent
$versionPath = Join-Path $repository 'VERSION'
$version = (Get-Content -LiteralPath $versionPath -Raw -Encoding UTF8).Trim()
if ($version -notmatch '^(\d+\.\d+\.\d+)(?:-[0-9A-Za-z.-]+)?$') {
    throw "Invalid VERSION value '$version' in $versionPath"
}
$numericVersion = $Matches[1] + '.0'

if ([string]::IsNullOrWhiteSpace($ReleaseDirectory)) {
    $ReleaseDirectory = Join-Path $repository "dist\release-$version"
}
$ReleaseDirectory = [System.IO.Path]::GetFullPath($ReleaseDirectory).TrimEnd('\', '/')

$savedHttpProxy = $env:HTTP_PROXY
$savedHttpsProxy = $env:HTTPS_PROXY
$stageFull = Join-Path $ReleaseDirectory 'stage-full'
$stagePortableRoot = Join-Path $ReleaseDirectory 'stage-portable'

try {
    if (-not [string]::IsNullOrWhiteSpace($LocalProxy)) {
        $env:HTTP_PROXY = $LocalProxy
        $env:HTTPS_PROXY = $LocalProxy
        Write-Host "Using explicit packaging proxy: $LocalProxy"
    }

    New-Item -ItemType Directory -Path $ReleaseDirectory -Force | Out-Null

    $makeNSIS = Get-BuildCommand @('makensis.exe', 'makensis') -Optional
    $localNsis = Join-Path $repository '.tools\nsis\nsis-3.13\makensis.exe'
    if (-not $makeNSIS -and (Test-Path -LiteralPath $localNsis -PathType Leaf)) {
        $makeNSIS = $localNsis
    }
    if (-not $makeNSIS) {
        Write-Host 'NSIS not found; installing verified NSIS compiler...'
        & (Join-Path $PSScriptRoot 'install-nsis.ps1') -Destination (Join-Path $repository '.tools\nsis')
        if (Test-Path -LiteralPath $localNsis -PathType Leaf) {
            $makeNSIS = $localNsis
        } else {
            $makeNSIS = Get-BuildCommand @('makensis.exe', 'makensis')
        }
    }

    if (Test-Path -LiteralPath $stageFull) { Remove-Item -LiteralPath $stageFull -Recurse -Force }
    if (Test-Path -LiteralPath $stagePortableRoot) { Remove-Item -LiteralPath $stagePortableRoot -Recurse -Force }

    $buildParams = @{
        OutputDirectory          = $stageFull
        IncludeWebView2Installer = $true
    }
    if ($SkipUI) { $buildParams['SkipUI'] = $true }
    if (-not [string]::IsNullOrWhiteSpace($RuntimeSourceDir)) { $buildParams['RuntimeSourceDir'] = $RuntimeSourceDir }
    if (-not [string]::IsNullOrWhiteSpace($LocalProxy)) { $buildParams['LocalProxy'] = $LocalProxy }
    Write-Host "Building full staging payload at $stageFull..."
    & (Join-Path $PSScriptRoot 'build-codex-cage-windows.ps1') @buildParams

    $manifestPath = Join-Path $stageFull 'CodexCage.install-files.json'
    $allFiles = @(Get-ChildItem -LiteralPath $stageFull -File -Recurse -Force | Where-Object { $_.FullName -ne $manifestPath })
    $entries = [System.Collections.Generic.List[object]]::new()
    foreach ($file in $allFiles) {
        $relative = [System.IO.Path]::GetRelativePath($stageFull, $file.FullName).Replace('\', '/')
        $entries.Add(@{
            path   = $relative
            sha256 = (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
        })
    }
    $utf8NoBom = [System.Text.UTF8Encoding]::new($false)
    $manifestJson = @{ version = 1; files = @($entries | Sort-Object { $_.path }) } | ConvertTo-Json -Depth 4
    [System.IO.File]::WriteAllText($manifestPath, $manifestJson, $utf8NoBom)

    $setupExe = Join-Path $ReleaseDirectory "CodexCage-$version-windows-amd64-setup.exe"
    if (Test-Path -LiteralPath $setupExe) { Remove-Item -LiteralPath $setupExe -Force }
    Write-Host "Building NSIS installer: $setupExe..."
    Invoke-BuildTool $makeNSIS @(
        '/V3',
        '/INPUTCHARSET', 'UTF8',
        "/DAPP_DIR=$stageFull",
        "/DVERSION=$version",
        "/DVERSION_NUMERIC=$numericVersion",
        "/DOUTPUT_FILE=$setupExe",
        "/DFILE_MANIFEST=$manifestPath",
        (Join-Path $repository 'packaging\windows\CodexCage.nsi')
    )

    $stagePortableApp = Join-Path $stagePortableRoot 'CodexCage'
    New-Item -ItemType Directory -Path $stagePortableApp -Force | Out-Null
    $excludedPortable = @(
        'resources/runtime/MicrosoftEdgeWebView2RuntimeInstallerX64.exe',
        'CodexCage.install-files.json'
    )
    foreach ($file in Get-ChildItem -LiteralPath $stageFull -File -Recurse -Force) {
        $relative = [System.IO.Path]::GetRelativePath($stageFull, $file.FullName).Replace('\', '/')
        if ($excludedPortable -contains $relative) { continue }
        $destination = Join-Path $stagePortableApp ($relative.Replace('/', '\'))
        $parent = Split-Path -Path $destination -Parent
        if ($parent -and -not (Test-Path -LiteralPath $parent)) {
            New-Item -ItemType Directory -Path $parent -Force | Out-Null
        }
        Copy-Item -LiteralPath $file.FullName -Destination $destination -Force
    }

    $portableZip = Join-Path $ReleaseDirectory "CodexCage-$version-windows-amd64-portable.zip"
    if (Test-Path -LiteralPath $portableZip) { Remove-Item -LiteralPath $portableZip -Force }
    Write-Host "Creating portable archive: $portableZip..."
    [System.IO.Compression.ZipFile]::CreateFromDirectory(
        $stagePortableRoot,
        $portableZip,
        [System.IO.Compression.CompressionLevel]::Optimal,
        $false
    )

    $depsPath = Join-Path $stageFull 'resources\dependencies.json'
    $deps = Get-Content -LiteralPath $depsPath -Raw -Encoding UTF8 | ConvertFrom-Json
    $mihomoSource = $deps.mihomoSource
    if (-not $mihomoSource -or -not $mihomoSource.file -or -not $mihomoSource.url -or -not $mihomoSource.hash) {
        throw "Invalid mihomoSource metadata in $depsPath"
    }
    $expectedHash = ([string]$mihomoSource.hash).ToLowerInvariant()
    $mihomoSourcePath = Join-Path $ReleaseDirectory ([string]$mihomoSource.file)
    $reuseSource = $false
    if (Test-Path -LiteralPath $mihomoSourcePath -PathType Leaf) {
        $existingHash = (Get-FileHash -LiteralPath $mihomoSourcePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($existingHash -eq $expectedHash) {
            $reuseSource = $true
            Write-Host "Reusing verified Mihomo source archive: $mihomoSourcePath"
        }
    }
    if (-not $reuseSource) {
        $partial = "$mihomoSourcePath.partial-$([guid]::NewGuid().ToString('N'))"
        try {
            Write-Host "Downloading Mihomo source archive from $($mihomoSource.url)..."
            Invoke-BuildTool 'curl.exe' @('-fL', '--retry', '3', '--retry-delay', '3', '-o', $partial, [string]$mihomoSource.url)
            $actualHash = (Get-FileHash -LiteralPath $partial -Algorithm SHA256).Hash.ToLowerInvariant()
            if ($actualHash -ne $expectedHash) {
                throw "Mihomo source archive SHA-256 mismatch. Expected $expectedHash, got $actualHash."
            }
            Move-Item -LiteralPath $partial -Destination $mihomoSourcePath -Force
        } finally {
            if (Test-Path -LiteralPath $partial) {
                Remove-Item -LiteralPath $partial -Force -ErrorAction SilentlyContinue
            }
        }
    }

    $releaseFiles = @($setupExe, $portableZip, $mihomoSourcePath)
    $sums = foreach ($file in $releaseFiles) {
        $digest = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant()
        "$digest  $([System.IO.Path]::GetFileName($file))"
    }
    $sumsPath = Join-Path $ReleaseDirectory 'SHA256SUMS'
    [System.IO.File]::WriteAllText($sumsPath, (($sums -join "`n") + "`n"), $utf8NoBom)

    Write-Host "Packaging completed successfully in $ReleaseDirectory"
} finally {
    $env:HTTP_PROXY = $savedHttpProxy
    $env:HTTPS_PROXY = $savedHttpsProxy
    if (Test-Path -LiteralPath $stageFull) {
        Remove-Item -LiteralPath $stageFull -Recurse -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path -LiteralPath $stagePortableRoot) {
        Remove-Item -LiteralPath $stagePortableRoot -Recurse -Force -ErrorAction SilentlyContinue
    }
}