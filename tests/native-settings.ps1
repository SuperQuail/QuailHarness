[CmdletBinding()]
param(
    [ValidateNotNullOrEmpty()][string]$Executable,
    [switch]$SelfCheck
)

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT') { throw 'Windows required.' }
$offline = @{ GOWORK = 'off'; GOPROXY = 'off'; GOSUMDB = 'off'; GOTOOLCHAIN = 'local' }
$previous = @{}
Push-Location -LiteralPath (Join-Path $PSScriptRoot 'native-live')
try {
    foreach ($key in $offline.Keys) {
        $previous[$key] = [Environment]::GetEnvironmentVariable($key)
        [Environment]::SetEnvironmentVariable($key, $offline[$key])
    }
    if ($SelfCheck) {
        go test -count=1 ./...
        if ($LASTEXITCODE -ne 0) { throw 'Self-check failed.' }
        go vet ./...
        if ($LASTEXITCODE -ne 0) { throw 'Go vet failed.' }
    } else {
        $options = @()
        if ($PSBoundParameters.ContainsKey('Executable')) { $options += "-exe=$Executable" }
        go run . @options
        if ($LASTEXITCODE -ne 0) { throw 'Isolated native test failed.' }
    }
} finally {
    Pop-Location
    foreach ($key in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previous[$key])
    }
}
