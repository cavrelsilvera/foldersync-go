# Shows and checks the signature of a Windows program on this machine.
# Usage: .\scripts\verify.ps1 dist\foldersync.exe
param([Parameter(Mandatory = $true)][string]$File)
$sig = Get-AuthenticodeSignature $File
Write-Host "File:        $File"
Write-Host "Status:      $($sig.Status)  ($($sig.StatusMessage))"
if ($sig.SignerCertificate) {
    Write-Host "Signed by:   $($sig.SignerCertificate.Subject)"
    Write-Host "Issued by:   $($sig.SignerCertificate.Issuer)"
    Write-Host "Thumbprint:  $($sig.SignerCertificate.Thumbprint)"
    Write-Host "Cert valid:  $($sig.SignerCertificate.NotBefore) to $($sig.SignerCertificate.NotAfter)"
}
if ($sig.TimeStamperCertificate) { Write-Host "Timestamp:   $($sig.TimeStamperCertificate.Subject)" }
else { Write-Host "Timestamp:   none" }
if ($sig.Status -ne "Valid") { exit 1 }
