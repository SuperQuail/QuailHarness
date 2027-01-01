param(
    [string]$Version = $env:QEGG_VERSION,
    [string]$MakeNSIS
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
if (!$Version) {
    $Version = (Get-Content -LiteralPath "$root\package.json" -Raw -Encoding UTF8 | ConvertFrom-Json).version
}
if ($Version -cnotmatch '\A(\d+)\.(\d+)\.(\d+)(?:-(?:alpha|beta|rc)\.\d+)?\z') {
    throw "Invalid installer version: $Version"
}
$fileVersion = '{0}.{1}.{2}.0' -f [uint16]$Matches[1], [uint16]$Matches[2], [uint16]$Matches[3]

if (!$MakeNSIS) {
    $compiler = Get-Command makensis.exe -CommandType Application -ErrorAction SilentlyContinue
    $MakeNSIS = @(
        $compiler.Source
        "${env:ProgramFiles(x86)}\NSIS\makensis.exe"
        "$env:ProgramFiles\NSIS\makensis.exe"
        "$env:LOCALAPPDATA\tauri\NSIS\makensis.exe"
    ) | Where-Object { $_ -and [IO.File]::Exists($_) } | Select-Object -First 1
}
if (!$MakeNSIS -or !(Test-Path -LiteralPath $MakeNSIS -PathType Leaf)) {
    throw 'Install NSIS 3 or pass -MakeNSIS with the path to makensis.exe.'
}

$bin = Join-Path $root 'build\bin'
$output = Join-Path $bin 'QuailHarness-windows-amd64-setup.exe'
$temp = Join-Path $bin ("setup-{0}.exe" -f [guid]::NewGuid())
$previousArch = $env:GOARCH
$previousVersion = $env:QEGG_VERSION
try {
    $env:GOARCH = 'amd64'
    $env:QEGG_VERSION = $Version
    & "$PSScriptRoot\build-desktop.bat" --no-pause
    if ($LASTEXITCODE) { throw "Desktop build failed ($LASTEXITCODE)." }
    if ([Diagnostics.FileVersionInfo]::GetVersionInfo("$bin\QuailHarness.exe").ProductVersion -cne $Version) {
        throw 'Unexpected desktop version.'
    }

    & $MakeNSIS /V2 /WX /INPUTCHARSET UTF8 "/DVERSION=$Version" "/DFILE_VERSION=$fileVersion" `
        "/DOUTPUT=$temp" "/DAPP=$bin\QuailHarness.exe" "/DICON=$root\internal\native\taskbar.ico" `
        "$PSScriptRoot\installer.nsi"
    if ($LASTEXITCODE -or !(Test-Path -LiteralPath $temp -PathType Leaf)) {
        throw "Installer build failed ($LASTEXITCODE)."
    }
    if ([Diagnostics.FileVersionInfo]::GetVersionInfo($temp).ProductVersion -cne $Version) {
        throw 'Unexpected installer version.'
    }
    # Replace only after a successful build. A locked previous installer stays intact.
    node -e "require('node:fs').renameSync(process.argv[1], process.argv[2])" $temp $output
    if ($LASTEXITCODE) { throw "Could not replace $output." }
    Write-Output "QuailHarness $Version  $output"
} finally {
    $env:GOARCH = $previousArch
    $env:QEGG_VERSION = $previousVersion
    if (Test-Path -LiteralPath $temp) { Remove-Item -LiteralPath $temp -Force }
}
