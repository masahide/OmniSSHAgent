# Exercise the real native tools in an isolated Go module. No release token or
# publishing command is used. The marker stands in for the next workflow step.
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
Set-StrictMode -Version Latest

$check = Join-Path $PSScriptRoot 'check-go.ps1'
$root = [IO.Directory]::CreateTempSubdirectory('omnisshagent-release-check-').FullName
$cases = @(
    @{ Source = 'func broken('; Expected = 'gofmt failed' }
    @{ Source = 'var value=1'; Expected = 'unformatted Go files' }
    @{ Source = "import `"fmt`"`n`n" + 'func example() { fmt.Printf("%d", "wrong") }'; Expected = 'go vet failed' }
    @{ Source = "import `"testing`"`n`nfunc TestGate(t *testing.T) { t.Fail() }"; Expected = 'go test failed' }
    @{ Source = 'var value = 1'; Expected = $null }
)

Push-Location -LiteralPath $root
try {
    New-Item -ItemType Directory -Path cmd, internal | Out-Null
    Set-Content -LiteralPath go.mod -Encoding ascii -Value "module example.org/releasecheck`n`ngo 1.25.6"
    foreach ($case in $cases) {
        $source = "package check`n`n" + $case.Source + "`n"
        # Write LF, so a passing fixture also passes gofmt on Windows.
        [IO.File]::WriteAllText((Join-Path $root 'internal/gate_test.go'), $source)
        $reachedBuild = $false
        $failure = $null
        try {
            & $check *> $null
            $reachedBuild = $true
        } catch {
            $failure = $_.Exception.Message
        }
        if ($failure -cne $case.Expected -or $reachedBuild -ne ($null -eq $case.Expected)) {
            throw "Unexpected release check result. Expected '$($case.Expected)', got '$failure', reached build $reachedBuild"
        }
        if ($reachedBuild) {
            Write-Host 'Valid module reached the build step.'
        } else {
            Write-Host "Stopped before build and publication ($failure)."
        }
    }
} finally {
    Pop-Location
    $resolved = (Resolve-Path -LiteralPath $root).ProviderPath
    $temp = (Resolve-Path -LiteralPath ([IO.Path]::GetTempPath())).ProviderPath.TrimEnd('\')
    if ((Split-Path -Parent $resolved) -ne $temp -or (Split-Path -Leaf $resolved) -notlike 'omnisshagent-release-check-*') {
        throw "Refusing unsafe test cleanup path $resolved"
    }
    Remove-Item -LiteralPath $resolved -Recurse -Force
}
