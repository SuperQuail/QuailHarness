# Run against the actual package in an account without a QuailHarness install.
$ErrorActionPreference = 'Stop'
$bin = Join-Path (Split-Path -Parent $PSScriptRoot) 'build\bin'
$setup = Get-Item -LiteralPath "$bin\QuailHarness-windows-amd64-setup.exe"
$desktop = Get-Item -LiteralPath "$bin\QuailHarness.exe"
if (!$desktop.VersionInfo.ProductVersion -or $desktop.VersionInfo.ProductVersion -cne $setup.VersionInfo.ProductVersion) {
    throw 'The installer and application must have the same version.'
}
$metadata = go version -m $desktop.FullName
if ($LASTEXITCODE -or !($metadata -match 'GOARCH=amd64') -or !($metadata -match 'GOOS=windows')) {
    throw 'Missing Windows x64 build information.'
}
$key = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\QuailHarness'
$shortcut = Join-Path ([Environment]::GetFolderPath('Programs')) 'QuailHarness.lnk'
if ((Test-Path -LiteralPath $key) -or (Test-Path -LiteralPath $shortcut)) {
    throw 'An existing QuailHarness installation or shortcut must not be touched.'
}
$folder = Join-Path ([IO.Path]::GetTempPath()) ("QuailHarness test " + [guid]::NewGuid())
$app = Join-Path $folder 'QuailHarness.exe'
$uninstall = Join-Path $folder 'Uninstall-QuailHarness.exe'
$sentinel = Join-Path $folder 'keep.txt'
$expected = (Get-FileHash -LiteralPath $desktop.FullName).Hash

function Invoke-InstallerTestStep([string]$Path, [string]$Options, [switch]$ExpectFailure) {
    $process = Start-Process -FilePath $Path -ArgumentList $Options -Wait -PassThru -WindowStyle Hidden
    if (($process.ExitCode -ne 0) -ne [bool]$ExpectFailure) {
        throw "Unexpected exit code $($process.ExitCode) from $Path."
    }
}

function Assert-InstalledDesktop {
    $entry = Get-ItemProperty -LiteralPath $key
    if ($entry.InstallLocation -ne $folder -or $entry.DisplayVersion -ne $setup.VersionInfo.ProductVersion -or
        $entry.UninstallString -ne ('"' + $uninstall + '"') -or !(Test-Path -LiteralPath $uninstall) -or
        !(Test-Path -LiteralPath $shortcut) -or (Get-FileHash -LiteralPath $app).Hash -ne $expected) {
        throw 'Installed files or uninstall registration do not match the build.'
    }
}

# NSIS consumes the rest of the command line after /D=, including spaces.
[void](New-Item -ItemType Directory -Path $folder)
Set-Content -LiteralPath $sentinel -Value 'keep'
try {
    Set-Content -LiteralPath $app -Value 'unrelated'
    Invoke-InstallerTestStep $setup.FullName "/S /D=$folder" -ExpectFailure
    if ((Get-Content -LiteralPath $app) -ne 'unrelated' -or (Test-Path -LiteralPath $key)) {
        throw 'Installer claimed an existing file.'
    }
    Remove-Item -LiteralPath $app
    Invoke-InstallerTestStep $setup.FullName "/S /D=$folder"
    Assert-InstalledDesktop
    $locked = [IO.File]::Open($app, 'Open', 'Read', 'Read')
    try {
        Invoke-InstallerTestStep $setup.FullName "/S /D=$folder" -ExpectFailure
        Invoke-InstallerTestStep $uninstall "/S _?=$folder" -ExpectFailure
    } finally {
        $locked.Dispose()
    }
    Assert-InstalledDesktop
    Set-Content -LiteralPath $app -Value 'old version'
    Invoke-InstallerTestStep $setup.FullName "/S /D=$folder"
    Assert-InstalledDesktop
} finally {
    $installed = Get-ItemProperty -LiteralPath $key -ErrorAction SilentlyContinue
    if ($installed.InstallLocation -eq $folder -and (Test-Path -LiteralPath $uninstall)) {
        Invoke-InstallerTestStep $uninstall '/S'
    }
}
foreach ($path in @($app, $uninstall, $key, $shortcut)) {
    if (Test-Path -LiteralPath $path) { throw "Uninstaller left $path behind." }
}
if ((Get-Content -LiteralPath $sentinel) -ne 'keep') { throw 'Uninstaller changed an unrelated file.' }
Remove-Item -LiteralPath $sentinel
[IO.Directory]::Delete($folder)
Write-Output 'NSIS install, locked update and uninstall, reinstall, file integrity and cleanup passed.'
