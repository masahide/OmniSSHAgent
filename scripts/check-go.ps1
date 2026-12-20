# Run from the module root. The release and Windows jobs share these checks.
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$expected = 'go' + (Get-Content -Raw -LiteralPath (Join-Path $PSScriptRoot '../.go-version')).Trim()
$info = go env -json GOVERSION GOROOT
if ($LASTEXITCODE -ne 0) { throw 'go env failed' }
$info = $info | ConvertFrom-Json
Write-Host "Using $($info.GOVERSION)"
if ($info.GOVERSION -cne $expected) { throw "Expected $expected" }

$unformatted = @(& (Join-Path $info.GOROOT 'bin/gofmt.exe') -l cmd internal)
if ($LASTEXITCODE -ne 0) { throw 'gofmt failed' }
if ($unformatted.Count -gt 0) {
    $unformatted | ForEach-Object { Write-Host "gofmt required: $_" }
    throw 'unformatted Go files'
}

go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }
go test ./...
if ($LASTEXITCODE -ne 0) { throw 'go test failed' }
