[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidatePattern('^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$')][string]$Version,
    [Parameter(Mandatory)][ValidatePattern('^[0-9a-f]{40}$')][string]$Commit,
    [Parameter(Mandatory)][string]$OutputDirectory,
    [ValidatePattern('^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$')]
    [string]$BuildTime = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ')
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

# Use a fresh directory outside the checkout. Even an untracked checksum
# created between builds would change the second binary's VCS metadata.
$dir = (New-Item -ItemType Directory -Path $OutputDirectory).FullName
$cli = 'github.com/masahide/OmniSSHAgent/internal/cli'
$ldflags = "-H=windowsgui -X $cli.Version=$Version -X $cli.Commit=$Commit -X $cli.BuildTime=$BuildTime"
Write-Host "Building $Version at $Commit with UTC build time $BuildTime"

$oldOS, $oldArch, $oldCGO = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
$assets = @()
try {
    $env:GOOS = 'windows'
    $env:CGO_ENABLED = '0'
    foreach ($arch in 'amd64', 'arm64') {
        $env:GOARCH = $arch
        $name = "OmniSSHAgent-windows-$arch.exe"
        $asset = Join-Path $dir $name
        go build -trimpath -buildvcs=true -ldflags $ldflags -o $asset ./cmd/omnisshagent
        if ($LASTEXITCODE -ne 0) { throw "release build failed for windows/$arch" }
        $assets += $asset
    }

    # Stamp on the Windows build host even if the caller set a cross target.
    # This must precede any future signing step and checksum generation.
    $env:GOARCH = go env GOHOSTARCH
    if ($LASTEXITCODE -ne 0) { throw 'cannot determine the Go host architecture' }
    go -C (Join-Path $PSScriptRoot 'releaseversion') run -mod=readonly . $Version @assets
    if ($LASTEXITCODE -ne 0) { throw 'Windows version stamping failed' }
} finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $oldOS, $oldArch, $oldCGO
}

foreach ($asset in $assets) {
    $name = Split-Path -Leaf $asset
    $hash = (Get-FileHash -LiteralPath $asset -Algorithm SHA256).Hash.ToLowerInvariant()
    "$hash  $name" | Set-Content -LiteralPath "$asset.sha256" -Encoding ascii
}

& (Join-Path $PSScriptRoot 'verify-release.ps1') -Version $Version -Commit $Commit -Directory $dir
