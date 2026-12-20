[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Version,
    [Parameter(Mandatory)][string]$Commit,
    [Parameter(Mandatory)][string]$Directory
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$expectedGo = 'go' + (Get-Content -Raw -LiteralPath (Join-Path $PSScriptRoot '../.go-version')).Trim()
$versionText = $Version -creplace '^v', ''
$numericVersion = ($versionText -split '-', 2)[0] + '.0'
foreach ($arch in 'amd64', 'arm64') {
    $name = "OmniSSHAgent-windows-$arch.exe"
    $asset = Join-Path $Directory $name
    $json = go version -m -json $asset
    if ($LASTEXITCODE -ne 0) { throw "cannot read build information for $name" }
    $info = $json | ConvertFrom-Json
    if ($info.GoVersion -cne $expectedGo -or $info.Main.Version -cne $Version -or
        $info.Path -cne 'github.com/masahide/OmniSSHAgent/cmd/omnisshagent') {
        throw "unexpected toolchain, version or command in $name ($($info.GoVersion), $($info.Main.Version), $($info.Path))"
    }
    $settings = @{}
    foreach ($entry in $info.Settings) { $settings[$entry.Key] = $entry.Value }
    $expected = @{
        GOOS = 'windows'
        GOARCH = $arch
        'vcs' = 'git'
        'vcs.revision' = $Commit
        'vcs.modified' = 'false'
    }
    foreach ($key in $expected.Keys) {
        if ($settings[$key] -cne $expected[$key]) {
            throw "$name reported $key=$($settings[$key]), expected $($expected[$key])"
        }
    }

    $pe = [Diagnostics.FileVersionInfo]::GetVersionInfo((Resolve-Path -LiteralPath $asset).ProviderPath)
    if ($pe.ProductName -cne 'OmniSSHAgent' -or $pe.OriginalFilename -cne 'OmniSSHAgent.exe' -or
        $pe.ProductVersion -cne $versionText -or $pe.FileVersion -cne $versionText -or
        $pe.ProductVersionRaw.ToString() -cne $numericVersion -or $pe.FileVersionRaw.ToString() -cne $numericVersion -or
        $pe.IsPreRelease -ne $versionText.Contains('-')) {
        throw "unexpected Windows VERSIONINFO for $name ($($pe.ProductName), $($pe.ProductVersion), $($pe.FileVersion))"
    }

    $hash = (Get-FileHash -LiteralPath $asset -Algorithm SHA256).Hash.ToLowerInvariant()
    $checksum = Get-Content -Raw -LiteralPath "$asset.sha256"
    if ($checksum.TrimEnd("`r", "`n") -cne "$hash  $name") { throw "invalid SHA-256 file for $name" }
    Write-Host "Verified $name $expectedGo $Version $Commit vcs.modified=false VERSIONINFO=$versionText SHA256=$hash"
}
