param([Parameter(Mandatory)][string]$Executable)
$ErrorActionPreference = 'Stop'
$path = (Resolve-Path -LiteralPath $Executable).Path

Add-Type -Name IconResources -Namespace Quail -MemberDefinition @'
[DllImport("shell32.dll", CharSet = CharSet.Unicode)]
public static extern uint ExtractIconEx(string path, int index, out IntPtr large, out IntPtr small, uint count);
[DllImport("user32.dll")]
public static extern bool DestroyIcon(IntPtr icon);
'@

# A negative index selects the resource ID. Check both shell sizes before publishing.
$large = $small = [IntPtr]::Zero
try {
    $loaded = [Quail.IconResources]::ExtractIconEx($path, -3, [ref]$large, [ref]$small, 1)
    if (!$loaded -or $large -eq [IntPtr]::Zero -or $small -eq [IntPtr]::Zero) {
        throw 'Windows could not extract the application icon'
    }
} finally {
    if ($large -ne [IntPtr]::Zero) { [void][Quail.IconResources]::DestroyIcon($large) }
    if ($small -ne [IntPtr]::Zero) { [void][Quail.IconResources]::DestroyIcon($small) }
}
