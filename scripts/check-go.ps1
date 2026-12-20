# Run from the module root. The release and Windows jobs share these checks.
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$expected = 'go' + (Get-Content -Raw -LiteralPath (Join-Path $PSScriptRoot '../.go-version')).Trim()
$info = go env -json GOVERSION GOROOT
if ($LASTEXITCODE -ne 0) { throw 'go env failed' }
$info = $info | ConvertFrom-Json
Write-Host "Using $($info.GOVERSION)"
if ($info.GOVERSION -cne $expected) { throw "Expected $expected" }

$versionTool = Join-Path $PSScriptRoot 'releaseversion'
$unformatted = @(& (Join-Path $info.GOROOT 'bin/gofmt.exe') -l cmd internal $versionTool)
if ($LASTEXITCODE -ne 0) { throw 'gofmt failed' }
if ($unformatted.Count -gt 0) {
    $unformatted | ForEach-Object { Write-Host "gofmt required: $_" }
    throw 'unformatted Go files'
}

go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }
go test ./...
if ($LASTEXITCODE -ne 0) { throw 'go test failed' }
go -C $versionTool vet ./...
if ($LASTEXITCODE -ne 0) { throw 'releaseversion go vet failed' }
# These tests also build the main module, which is outside Go's test cache key.
go -C $versionTool test -count=1 ./...
if ($LASTEXITCODE -ne 0) { throw 'releaseversion go test failed' }
