#!/bin/sh
# Shows and checks the signature of a Windows program.
# Usage: scripts/verify.sh dist/foldersync.exe [trusted-certificate.pem]
# Without a second argument it trusts the certificate named in signing.env,
# or the system certificate authorities when signing.env names none.
root=$(cd "$(dirname "$0")/.." && pwd)
file=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
sysca=/etc/ssl/certs/ca-certificates.crt
ca="$2"
cd "$root"
if [ -z "$ca" ] && [ -f "${SIGN_CONFIG:-signing.env}" ]; then
  . "${SIGN_CONFIG:-./signing.env}"
  [ -z "$SIGN_PFX" ] && [ -z "$SIGN_PKCS11_MODULE" ] && ca="$SIGN_CERT"
fi
[ -n "$ca" ] || ca="$sysca"
echo "verify: trusting $ca"
out=$(osslsigncode verify -in "$file" -CAfile "$ca" -TSA-CAfile "$sysca" 2>&1)
status=$?
echo "$out" | grep -E "Message digest algorithm|Current message digest|Calculated message digest|Subject:|Issuer :|Serial :|Certificate expiration|notAfter|Timestamp time|Signing time|Timestamp Verified|Signature verification|Number of verified|Succeeded|Failed|error" 
exit $status
