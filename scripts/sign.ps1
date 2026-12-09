# Signs a Windows program with signtool, using the settings in signing.env.
# Usage: .\scripts\sign.ps1 dist\foldersync.exe
#        .\scripts\sign.ps1 dist\foldersync.exe -TimestampOnly
# -TimestampOnly adds an RFC 3161 timestamp to a program that is already signed.
param([Parameter(Mandatory = $true)][string]$File, [switch]$TimestampOnly)
$ErrorActionPreference = "Stop"
$root = Split-Path $PSScriptRoot -Parent
$cfgPath = if ($env:SIGN_CONFIG) { $env:SIGN_CONFIG } else { Join-Path $root "signing.env" }
if (-not (Test-Path $cfgPath) -and -not $TimestampOnly) { Write-Host "signing: no signing.env found, $File stays unsigned"; exit 0 }

$cfg = @{}
if (Test-Path $cfgPath) {
    foreach ($line in Get-Content $cfgPath) {
        if ($line -match '^\s*([A-Z0-9_]+)\s*=\s*"?(.*?)"?\s*$') { $cfg[$Matches[1]] = $Matches[2] }
    }
}
function Rooted($p) { if ([IO.Path]::IsPathRooted($p)) { $p } else { Join-Path $root $p } }

$signtool = (Get-Command signtool.exe -ErrorAction SilentlyContinue).Source
if (-not $signtool) {
    $signtool = Get-ChildItem "${env:ProgramFiles(x86)}\Windows Kits\10\bin\*\x64\signtool.exe" -ErrorAction SilentlyContinue |
        Sort-Object FullName -Descending | Select-Object -First 1 -ExpandProperty FullName
}
if (-not $signtool) { throw "signtool.exe not found. Install the Windows SDK (component: Windows SDK Signing Tools)." }

if ($TimestampOnly) {
    $url = if ($cfg.SIGN_TIMESTAMP_URL) { $cfg.SIGN_TIMESTAMP_URL } else { "http://timestamp.digicert.com" }
    & $signtool timestamp /tr $url /td SHA256 $File
    if ($LASTEXITCODE -ne 0) { throw "signtool failed with exit code $LASTEXITCODE" }
    Write-Host "signing: timestamp added to $File"
    exit 0
}

$a = @("sign", "/fd", "SHA256", "/d", $(if ($cfg.SIGN_NAME) { $cfg.SIGN_NAME } else { "FolderSync" }))
if ($cfg.SIGN_URL) { $a += @("/du", $cfg.SIGN_URL) }
if ($cfg.SIGN_TIMESTAMP_URL) { $a += @("/tr", $cfg.SIGN_TIMESTAMP_URL, "/td", "SHA256") }
if ($cfg.SIGN_AZURE_DLIB) {
    $a += @("/dlib", $cfg.SIGN_AZURE_DLIB, "/dmdf", (Rooted $cfg.SIGN_AZURE_METADATA))
} elseif ($cfg.SIGN_THUMBPRINT) {
    $a += @("/sha1", ($cfg.SIGN_THUMBPRINT -replace '[\s:]', ''))
} elseif ($cfg.SIGN_PFX) {
    $a += @("/f", (Rooted $cfg.SIGN_PFX))
    if ($cfg.SIGN_PFX_PASSWORD_FILE) { $a += @("/p", (Get-Content (Rooted $cfg.SIGN_PFX_PASSWORD_FILE) -TotalCount 1)) }
} else {
    throw "signing.env names no certificate that signtool can use. Set SIGN_THUMBPRINT, SIGN_PFX, or SIGN_AZURE_DLIB."
}
& $signtool @a $File
if ($LASTEXITCODE -ne 0) { throw "signtool failed with exit code $LASTEXITCODE" }
Write-Host "signing: signed $File"
