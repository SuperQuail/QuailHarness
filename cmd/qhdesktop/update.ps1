# Embedded in qhdesktop. Keep all paths and restart arguments out of the script text.
$ErrorActionPreference = 'Stop'
$parent = [Diagnostics.Process]::GetProcessById([int]$env:QH_UPDATE_PID)
$null = $parent.Handle
$app = $env:QH_UPDATE_APP
$setup = $env:QH_UPDATE_SETUP
$folder = [IO.Path]::GetDirectoryName($setup)
$restart = [Diagnostics.ProcessStartInfo]::new($app, $env:QH_UPDATE_ARGS)
$restart.WorkingDirectory = $env:QH_UPDATE_CWD
$restart.UseShellExecute = $false
$install = [Diagnostics.ProcessStartInfo]::new($setup, '/S')
$install.WorkingDirectory = $folder
$install.UseShellExecute = $false

# Check the bytes again and deny writes/deletions from here through NSIS exit.
$file = [IO.File]::OpenRead($setup)
$ready = $false
try {
    $hash = [Security.Cryptography.SHA256]::Create()
    if ([BitConverter]::ToString($hash.ComputeHash($file)).Replace('-', '') -ne $env:QH_UPDATE_HASH) { exit 1 }
    $key = 'HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Uninstall\QuailHarness'
    if ([Microsoft.Win32.Registry]::GetValue($key, 'InstallLocation', '') -ne [IO.Path]::GetDirectoryName($app)) { exit 1 }
    foreach ($name in 'PID','APP','SETUP','HASH','CWD','ARGS') {
        [Environment]::SetEnvironmentVariable(('QH_UPDATE_' + $name), $null)
    }
    [Console]::OpenStandardOutput().WriteByte(49)
    $ready = $true
    if (!$parent.WaitForExit(120000)) { throw 'timeout' }
    $process = [Diagnostics.Process]::Start($install)
    $process.WaitForExit()
    if ($process.ExitCode -ne 0) { throw 'install' }
    $null = [Diagnostics.Process]::Start($restart)
} catch {
    if ($ready) {
        Add-Type -AssemblyName System.Windows.Forms
        [void][Windows.Forms.MessageBox]::Show('更新失败，请重新打开 QuailHarness 后重试。', 'QuailHarness')
    }
    exit 1
} finally {
    $file.Dispose()
    if ($ready) {
        [IO.File]::Delete($setup)
        [IO.File]::Delete([IO.Path]::Combine($folder, 'checksums.txt'))
        [IO.Directory]::Delete($folder)
    }
}
