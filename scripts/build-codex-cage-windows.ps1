#requires -Version 7.0
[CmdletBinding()]
param(
    [switch]$SkipUI,
    [string]$OutputDirectory = '',
    [string]$RuntimeSourceDir = '',
    [switch]$IncludeWebView2Installer,
    [switch]$CreateDesktopShortcut,
    [string]$DesktopShortcutPath = '',
    [string]$LocalProxy = ''
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

. (Join-Path $PSScriptRoot 'windows-common.ps1')

function Compress-GZipFile {
    param(
        [Parameter(Mandatory = $true)][string]$SourcePath,
        [Parameter(Mandatory = $true)][string]$DestinationPath
    )
    $parent = Split-Path -Path $DestinationPath -Parent
    if ($parent -and -not (Test-Path -LiteralPath $parent)) {
        New-Item -ItemType Directory -Path $parent -Force | Out-Null
    }
    $inputStream = [System.IO.File]::OpenRead($SourcePath)
    try {
        $outputStream = [System.IO.File]::Create($DestinationPath)
        try {
            $gzip = New-Object System.IO.Compression.GZipStream(
                $outputStream,
                [System.IO.Compression.CompressionLevel]::Optimal,
                $true
            )
            try {
                $inputStream.CopyTo($gzip)
            } finally {
                $gzip.Dispose()
            }
        } finally {
            $outputStream.Dispose()
        }
    } finally {
        $inputStream.Dispose()
    }
}

function New-CodexTailnetAssets {
    param(
        [Parameter(Mandatory = $true)][string]$GoExe,
        [Parameter(Mandatory = $true)][string]$Repository,
        [Parameter(Mandatory = $true)][string]$StageDir
    )
    $savedGoOS = $env:GOOS
    $savedGoArch = $env:GOARCH
    $savedCGO = $env:CGO_ENABLED
    try {
        $tailnetAssets = Join-Path $Repository 'internal\tailnetassets\assets'
        New-Item -ItemType Directory -Path $tailnetAssets -Force | Out-Null
        foreach ($tailnetArch in @('amd64', 'arm64')) {
            $env:GOOS = 'linux'
            $env:GOARCH = $tailnetArch
            $env:CGO_ENABLED = '0'
            $tailnetBinary = Join-Path $StageDir ("cage-tailnet-linux-$tailnetArch")
            $tailnetTarget = Join-Path $tailnetAssets ("cage-tailnet-linux-$tailnetArch.gz")
            Push-Location (Join-Path $Repository 'tools\tailnet')
            try {
                Write-Host "Building tailnet helper for linux/$tailnetArch..."
                Invoke-BuildTool $GoExe @('build', '-trimpath', '-ldflags', '-s -w', '-o', $tailnetBinary, '.')
            } finally {
                Pop-Location
            }
            Compress-GZipFile -SourcePath $tailnetBinary -DestinationPath $tailnetTarget
        }
    } finally {
        $env:GOOS = $savedGoOS
        $env:GOARCH = $savedGoArch
        $env:CGO_ENABLED = $savedCGO
    }
}

function Copy-DirectoryFiltered {
    param(
        [Parameter(Mandatory = $true)][string]$SourceDir,
        [Parameter(Mandatory = $true)][string]$DestinationDir,
        [string[]]$ExcludeFileNames = @()
    )
    New-Item -ItemType Directory -Path $DestinationDir -Force | Out-Null
    foreach ($file in Get-ChildItem -LiteralPath $SourceDir -File -Recurse -Force) {
        if ($ExcludeFileNames -contains $file.Name) { continue }
        $relative = [System.IO.Path]::GetRelativePath($SourceDir, $file.FullName)
        $target = Join-Path $DestinationDir $relative
        $targetParent = Split-Path -Path $target -Parent
        if ($targetParent -and -not (Test-Path -LiteralPath $targetParent)) {
            New-Item -ItemType Directory -Path $targetParent -Force | Out-Null
        }
        Copy-Item -LiteralPath $file.FullName -Destination $target -Force
    }
}

$repository = Split-Path -Path $PSScriptRoot -Parent
if ([string]::IsNullOrWhiteSpace($OutputDirectory)) {
    $OutputDirectory = Join-Path $repository 'dist\CodexCage'
}
$OutputDirectory = [System.IO.Path]::GetFullPath($OutputDirectory).TrimEnd('\', '/')
$resourcesDir = Join-Path $OutputDirectory 'resources'

if ([string]::IsNullOrWhiteSpace($RuntimeSourceDir)) {
    if (-not [string]::IsNullOrWhiteSpace($env:CODEX_CAGE_RUNTIME_DIR)) {
        $RuntimeSourceDir = $env:CODEX_CAGE_RUNTIME_DIR
    } else {
        $RuntimeSourceDir = Join-Path $repository 'dist\CodexCage\resources'
    }
}
$RuntimeSourceDir = [System.IO.Path]::GetFullPath($RuntimeSourceDir).TrimEnd('\', '/')

if (-not (Test-Path -LiteralPath $RuntimeSourceDir -PathType Container)) {
    throw "Runtime source directory not found: '$RuntimeSourceDir'. Pass -RuntimeSourceDir <path> or set CODEX_CAGE_RUNTIME_DIR."
}

Assert-NoCageDataInBuildOutput $OutputDirectory

$requiredRuntimeFiles = @(
    'mihomo.exe',
    'cloud-linux-amd64.tar',
    'cloud-linux-amd64.tar.sha256',
    'dependencies.json',
    'runtime\conpty\conpty.dll',
    'runtime\conpty\OpenConsole.exe',
    'runtime\qemu\qemu-system-x86_64.exe'
)
foreach ($rel in $requiredRuntimeFiles) {
    $candidate = Join-Path $RuntimeSourceDir $rel
    if (-not (Test-Path -LiteralPath $candidate -PathType Leaf)) {
        throw "Required runtime file is missing: $candidate"
    }
}
$requiredOpensshDir = Join-Path $RuntimeSourceDir 'runtime\openssh'
if (-not (Test-Path -LiteralPath $requiredOpensshDir -PathType Container)) {
    throw "Required runtime directory is missing: $requiredOpensshDir"
}
$webView2FileName = 'MicrosoftEdgeWebView2RuntimeInstallerX64.exe'
if ($IncludeWebView2Installer) {
    $webView2Source = Join-Path $RuntimeSourceDir "runtime\$webView2FileName"
    if (-not (Test-Path -LiteralPath $webView2Source -PathType Leaf)) {
        throw "Requested -IncludeWebView2Installer, but file is missing: $webView2Source"
    }
}

$portableGoBin = Join-Path $repository '.tools\go\bin'
$stageDir = Join-Path ([System.IO.Path]::GetTempPath()) ('codex-cage-build-' + [guid]::NewGuid().ToString('N'))

$savedPath = $env:PATH
$savedHttpProxy = $env:HTTP_PROXY
$savedHttpsProxy = $env:HTTPS_PROXY
$savedGoOS = $env:GOOS
$savedGoArch = $env:GOARCH
$savedCGO = $env:CGO_ENABLED

Push-Location $repository
try {
    Assert-WindowsRepositoryLinks $repository

    if (Test-Path -LiteralPath $portableGoBin) {
        $env:PATH = "$portableGoBin;$env:PATH"
    }
    if (-not [string]::IsNullOrWhiteSpace($LocalProxy)) {
        $env:HTTP_PROXY = $LocalProxy
        $env:HTTPS_PROXY = $LocalProxy
        Write-Host "Using explicit build proxy: $LocalProxy"
    }

    $goExe = Get-BuildCommand @('go.exe', 'go')
    $dotnetExe = Get-BuildCommand @('dotnet.exe', 'dotnet')
    $npmExe = $null
    if (-not $SkipUI) {
        $npmExe = Get-BuildCommand @('npm.cmd', 'npm')
    }

    $versionPath = Join-Path $repository 'VERSION'
    $version = (Get-Content -LiteralPath $versionPath -Raw -Encoding UTF8).Trim()
    if ($version -notmatch '^(\d+\.\d+\.\d+)(?:-[0-9A-Za-z.-]+)?$') {
        throw "Invalid VERSION value '$version' in $versionPath"
    }
    $assemblyVersion = $Matches[1]

    $limaVersionPath = Join-Path $repository 'internal\limaembed\lima-version'
    $limaVersion = (Get-Content -LiteralPath $limaVersionPath -Raw -Encoding UTF8).Trim()
    if (-not $limaVersion) {
        throw "Empty lima-version in $limaVersionPath"
    }

    New-Item -ItemType Directory -Path $stageDir -Force | Out-Null
    New-Item -ItemType Directory -Path $resourcesDir -Force | Out-Null

    if (-not $SkipUI) {
        Write-Host 'Installing UI dependencies and building frontend...'
        Invoke-BuildTool $npmExe @('--prefix', 'ui', 'ci', '--include=dev', '--no-audit', '--no-fund')
        Invoke-BuildTool $npmExe @('run', '--prefix', 'ui', 'build')
    } else {
        Write-Host 'Skipping UI build (-SkipUI specified).'
    }

    Write-Host "Building lima-guestagent ($limaVersion) for linux/amd64..."
    $limaAssetsDir = Join-Path $repository 'internal\limaembed\assets'
    New-Item -ItemType Directory -Path $limaAssetsDir -Force | Out-Null
    $guestBinary = Join-Path $limaAssetsDir 'lima-guestagent.Linux-x86_64'
    $guestArchive = "$guestBinary.gz"
    $env:GOOS = 'linux'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    Invoke-BuildTool $goExe @(
        'build',
        '-trimpath',
        '-ldflags', "-s -w -X github.com/lima-vm/lima/v2/pkg/version.Version=$limaVersion",
        '-o', $guestBinary,
        'github.com/lima-vm/lima/v2/cmd/lima-guestagent'
    )
    Compress-GZipFile -SourcePath $guestBinary -DestinationPath $guestArchive
    Remove-Item -LiteralPath $guestBinary -Force

    Write-Host 'Copying Lima templates...'
    $templatesTarget = Join-Path $limaAssetsDir 'templates'
    New-Item -ItemType Directory -Path $templatesTarget -Force | Out-Null
    Copy-Item -Path (Join-Path $repository 'third_party\lima\templates\*') -Destination $templatesTarget -Recurse -Force

    New-CodexTailnetAssets -GoExe $goExe -Repository $repository -StageDir $stageDir

    Write-Host "Building cage.exe ($version) for windows/amd64..."
    $cageExe = Join-Path $resourcesDir 'cage.exe'
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $tags = 'external_hcs,external_wsl2,yq_noxml,yq_nolua,yq_noini,yq_nohcl,yq_notoml,yq_noprops,yq_nocsv,yq_nouri,yq_nobase64,yq_nosh,yq_noshell'
    $ldflags = "-s -w -X github.com/Lee-xeo/Claude-Cage/internal/version.Version=$version -X github.com/lima-vm/lima/v2/pkg/version.Version=$limaVersion"
    Invoke-BuildTool $goExe @('build', '-trimpath', '-tags', $tags, '-ldflags', $ldflags, '-o', $cageExe, './cmd/cage')

    Write-Host 'Verifying embedded VM and web assets...'
    Invoke-BuildTool $cageExe @('verify-vm-assets')
    Invoke-BuildTool $cageExe @('verify-web-assets')

    Write-Host "Publishing CodexCage desktop launcher ($version)..."
    Invoke-BuildTool $dotnetExe @(
        'publish',
        'desktop/windows/Cage.Windows.csproj',
        '-c', 'Release',
        '-r', 'win-x64',
        '--self-contained', 'true',
        '-p:EnableWindowsTargeting=true',
        '-p:PublishSingleFile=true',
        '-p:RestoreLockedMode=false',
        '-p:RestoreForceEvaluate=true',
        "-p:Version=$assemblyVersion",
        "-p:InformationalVersion=$version",
        '-o', $OutputDirectory
    )
    Get-ChildItem -LiteralPath $OutputDirectory -File |
        Where-Object { $_.Extension -in @('.pdb', '.xml') } |
        Remove-Item -Force

    $sameRuntimeDir = [string]::Equals($RuntimeSourceDir, $resourcesDir, [StringComparison]::OrdinalIgnoreCase)
    if ($sameRuntimeDir) {
        Write-Host "RuntimeSourceDir matches output resources directory ($resourcesDir); skipping self-copy."
    } else {
        Write-Host "Copying runtime resources from $RuntimeSourceDir..."
        foreach ($fileName in @('mihomo.exe', 'cloud-linux-amd64.tar', 'cloud-linux-amd64.tar.sha256', 'dependencies.json')) {
            Copy-Item -LiteralPath (Join-Path $RuntimeSourceDir $fileName) -Destination (Join-Path $resourcesDir $fileName) -Force
        }
        $sourceRuntimeDir = Join-Path $RuntimeSourceDir 'runtime'
        $targetRuntimeDir = Join-Path $resourcesDir 'runtime'
        if (Test-Path -LiteralPath $targetRuntimeDir) {
            Remove-Item -LiteralPath $targetRuntimeDir -Recurse -Force
        }
        $excludedRuntime = if ($IncludeWebView2Installer) { @() } else { @($webView2FileName) }
        Copy-DirectoryFiltered -SourceDir $sourceRuntimeDir -DestinationDir $targetRuntimeDir -ExcludeFileNames $excludedRuntime

        $sourceLicensesDir = Join-Path $RuntimeSourceDir 'licenses'
        if (Test-Path -LiteralPath $sourceLicensesDir -PathType Container) {
            $targetLicensesDir = Join-Path $resourcesDir 'licenses'
            if (Test-Path -LiteralPath $targetLicensesDir) {
                Remove-Item -LiteralPath $targetLicensesDir -Recurse -Force
            }
            Copy-Item -LiteralPath $sourceLicensesDir -Destination $targetLicensesDir -Recurse -Force
        }
    }

    $outputLicensesDir = Join-Path $resourcesDir 'licenses'
    New-Item -ItemType Directory -Path $outputLicensesDir -Force | Out-Null
    Copy-Item -LiteralPath (Join-Path $repository 'LICENSE') -Destination (Join-Path $OutputDirectory 'LICENSE.txt') -Force
    Copy-Item -LiteralPath (Join-Path $repository 'LICENSE') -Destination (Join-Path $outputLicensesDir 'LICENSE') -Force
    Copy-Item -LiteralPath (Join-Path $repository 'NOTICE') -Destination (Join-Path $outputLicensesDir 'NOTICE') -Force

    $utf8NoBom = [System.Text.UTF8Encoding]::new($false)
    [System.IO.File]::WriteAllText((Join-Path $OutputDirectory 'version.txt'), $version, $utf8NoBom)
    [System.IO.File]::WriteAllText((Join-Path $OutputDirectory 'CodexCage.install-id'), 'io.github.xxiaer.codex-cage', $utf8NoBom)

    if ($CreateDesktopShortcut) {
        if ([string]::IsNullOrWhiteSpace($DesktopShortcutPath)) {
            $DesktopShortcutPath = Join-Path ([Environment]::GetFolderPath('Desktop')) 'Codex Cage.lnk'
        }
        Write-Host "Creating desktop shortcut at $DesktopShortcutPath..."
        $shortcutParent = Split-Path -Path $DesktopShortcutPath -Parent
        if ($shortcutParent -and -not (Test-Path -LiteralPath $shortcutParent)) {
            New-Item -ItemType Directory -Path $shortcutParent -Force | Out-Null
        }
        $codexExe = Join-Path $OutputDirectory 'CodexCage.exe'
        $shell = New-Object -ComObject WScript.Shell
        $shortcut = $null
        try {
            $shortcut = $shell.CreateShortcut($DesktopShortcutPath)
            $shortcut.TargetPath = $codexExe
            $shortcut.IconLocation = "$codexExe,0"
            $shortcut.WorkingDirectory = $OutputDirectory
            $shortcut.Description = 'Codex Cage'
            $shortcut.Save()
        } finally {
            if ($null -ne $shortcut) {
                [void][System.Runtime.InteropServices.Marshal]::ReleaseComObject($shortcut)
            }
            [void][System.Runtime.InteropServices.Marshal]::ReleaseComObject($shell)
        }
    }

    Write-Host "Build completed successfully: $OutputDirectory"
} finally {
    Pop-Location
    $env:PATH = $savedPath
    $env:HTTP_PROXY = $savedHttpProxy
    $env:HTTPS_PROXY = $savedHttpsProxy
    $env:GOOS = $savedGoOS
    $env:GOARCH = $savedGoArch
    $env:CGO_ENABLED = $savedCGO
    if (Test-Path -LiteralPath $stageDir) {
        Remove-Item -LiteralPath $stageDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}