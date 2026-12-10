# Build two standalone binaries into .\dist. Requires Go 1.26 or newer.
#   dist\foldersync.exe   Windows desktop app
#   dist\foldersync       Linux build
# The Windows program is signed by scripts\sign.ps1 when signing.env exists.
$ErrorActionPreference = "Stop"
$savedBuildEnv = @{}
foreach ($name in "CGO_ENABLED", "GOARCH", "GOOS") {
    $savedBuildEnv[$name] = [Environment]::GetEnvironmentVariable($name, "Process")
}
Push-Location $PSScriptRoot
try {
    New-Item -ItemType Directory -Force dist | Out-Null
    $env:CGO_ENABLED = "0"
    $env:GOARCH = "amd64"
    $env:GOOS = "windows"
    go build -trimpath -ldflags "-H=windowsgui" -o dist\foldersync.exe .
    if ($LASTEXITCODE -ne 0) { throw "Windows build failed." }
    & (Join-Path $PSScriptRoot "scripts\sign.ps1") dist\foldersync.exe
    $env:GOOS = "linux"
    go build -trimpath -o dist\foldersync .
    if ($LASTEXITCODE -ne 0) { throw "Linux build failed." }
    Copy-Item internal\notices\THIRD_PARTY_NOTICES.txt dist\THIRD_PARTY_NOTICES.txt
    Write-Host "Built dist\foldersync.exe, dist\foldersync and dist\THIRD_PARTY_NOTICES.txt."
} finally {
    Pop-Location
    foreach ($name in $savedBuildEnv.Keys) {
        [Environment]::SetEnvironmentVariable($name, $savedBuildEnv[$name], "Process")
    }
}
