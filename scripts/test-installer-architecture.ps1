[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidateSet("amd64", "arm64")]
    [string]$ExpectedArchitecture
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version Latest

# Run the production selector without executing the rest of the standalone installer.
$installer = Join-Path (Split-Path -Parent $PSScriptRoot) "install.ps1"
$parseErrors = $null
$tree = [System.Management.Automation.Language.Parser]::ParseFile($installer, [ref]$null, [ref]$parseErrors)
if ($parseErrors) {
    throw $parseErrors
}
$selector = $tree.Find({
    param($node)
    $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and
        $node.Name -eq "Get-OmniSSHAgentReleaseArchitecture"
}, $false).Body.GetScriptBlock()

# IsWow64Process2 reports IMAGE_FILE_MACHINE_UNKNOWN (0) for a native process.
$cases = @(
    @{ Name = "native Arm64"; Process = 0;      Native = 0xAA64; Expected = "arm64" }
    @{ Name = "x86 on Arm64"; Process = 0x014C; Native = 0xAA64; Expected = "arm64" }
    @{ Name = "x64 on Arm64"; Process = 0x8664; Native = 0xAA64; Expected = "arm64" }
    @{ Name = "native x64";   Process = 0;      Native = 0x8664; Expected = "amd64" }
    @{ Name = "x86 on x64";   Process = 0x014C; Native = 0x8664; Expected = "amd64" }
)
foreach ($case in $cases) {
    $actual = & $selector {
        param($processMachine, $nativeMachine)
        $processMachine.Value = [uint16]$case.Process
        $nativeMachine.Value = [uint16]$case.Native
        return $true
    }
    if ($actual -cne $case.Expected) {
        throw "Wrong asset for $($case.Name). Expected '$($case.Expected)', got '$actual'."
    }
}

foreach ($case in @(
    @{ Query = { return $false }; Expected = "Could not detect the native Windows architecture.*" }
    @{ Query = { throw "API unavailable" }; Expected = "Could not detect the native Windows architecture.*" }
    @{ Query = { param($process, $native) $native.Value = [uint16]0x014C; return $true }; Expected = "Unsupported Windows machine type 0x014C.*" }
    @{ Query = { return $true }; Expected = "Unsupported Windows machine type 0x0000.*" }
)) {
    $failure = $null
    try {
        $null = & $selector $case.Query
    } catch {
        $failure = $_.Exception.Message
    }
    if ($failure -notlike $case.Expected) {
        throw "Expected '$($case.Expected)', got '$failure'."
    }
}

$actual = & $selector
if ($actual -cne $ExpectedArchitecture) {
    throw "Expected the '$ExpectedArchitecture' asset on this host, got '$actual'."
}
Write-Host "Installer architecture checks passed. Native asset is $actual."
